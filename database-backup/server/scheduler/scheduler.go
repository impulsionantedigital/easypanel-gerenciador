// Package scheduler enqueues cron backups, sweeps stale jobs, applies
// retention and backs up the central SQLite database.
package scheduler

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

var (
	// ErrAlreadyRunning is returned for a manual backup when one is pending/running.
	ErrAlreadyRunning = errors.New("scheduler: backup already pending or running")
	// ErrTargetUnavailable is returned for missing targets or revoked agents.
	ErrTargetUnavailable = errors.New("scheduler: target unavailable")
	// ErrSkipped is returned for a scheduled run that was intentionally skipped.
	ErrSkipped = errors.New("scheduler: scheduled run skipped")
)

const (
	TriggerSchedule = "schedule"
	TriggerManual   = "manual"

	unackedAfter = 2 * time.Minute // Ruling H
	// agentOfflineAfter mirrors the admin API's online window: pending jobs only expire for agents silent longer than this.
	agentOfflineAfter = 3 * time.Minute
)

// ObjectStore is the subset of s3store.Store the scheduler needs.
type ObjectStore interface {
	Upload(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error)
	Delete(ctx context.Context, key string) error
	Head(ctx context.Context, key string) (map[string]string, int64, error)
	ListPrefix(ctx context.Context, prefix string) ([]s3store.Object, error)
}

type Config struct {
	PendingExpiry, StaleTimeout time.Duration
	SelfBackupCron              string
	SelfBackupRetention         int
	// Now is the clock; defaults to time.Now.
	Now func() time.Time
}

type UpcomingRun struct {
	TargetID int64
	At       time.Time
}

type Scheduler struct {
	st  *store.Store
	s3  ObjectStore
	loc *time.Location
	cfg Config

	mu        sync.Mutex
	enqueueMu sync.Mutex
	started   bool
	cron      *cron.Cron
	entries   map[int64]cron.EntryID
	schedules map[int64]cron.Schedule
}

var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// ValidateCron checks a standard 5-field cron expression.
func ValidateCron(expr string) error {
	if e := strings.TrimSpace(expr); strings.HasPrefix(e, "TZ=") || strings.HasPrefix(e, "CRON_TZ=") {
		return errors.New("scheduler: timezone prefix not allowed in cron expression")
	}
	_, err := parser.Parse(expr)
	return err
}

func New(st *store.Store, s3 ObjectStore, loc *time.Location, cfg Config) *Scheduler {
	if loc == nil {
		loc = time.UTC
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Scheduler{
		st: st, s3: s3, loc: loc, cfg: cfg,
		cron: cron.New(cron.WithLocation(loc), cron.WithParser(parser),
			cron.WithChain(cron.Recover(cron.PrintfLogger(log.New(os.Stderr, "scheduler: ", log.LstdFlags))))),
		entries:   map[int64]cron.EntryID{},
		schedules: map[int64]cron.Schedule{},
	}
}

func (s *Scheduler) now() time.Time { return s.cfg.Now() }

// Start runs the cron, the minute sweep and the self-backup until ctx is done.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()
	if err := s.Reload(); err != nil {
		log.Printf("scheduler: reload: %v", err)
	}
	if _, err := s.cron.AddFunc("* * * * *", func() { s.Sweep(s.now()) }); err != nil {
		log.Printf("scheduler: sweep: %v", err)
	}
	if s.cfg.SelfBackupCron != "" {
		if _, err := s.cron.AddFunc(s.cfg.SelfBackupCron, func() {
			if err := s.SelfBackup(ctx, s.now()); err != nil {
				log.Printf("scheduler: self-backup: %v", err)
			}
		}); err != nil {
			log.Printf("scheduler: self-backup cron %q: %v", s.cfg.SelfBackupCron, err)
		}
	}
	s.cron.Start()
	<-ctx.Done()
	<-s.cron.Stop().Done()
}

// Reload rebuilds the per-target cron entries from the store.
func (s *Scheduler) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	targets, err := s.st.ListTargets()
	if err != nil {
		return err
	}
	for _, id := range s.entries {
		s.cron.Remove(id)
	}
	s.entries = map[int64]cron.EntryID{}
	s.schedules = map[int64]cron.Schedule{}
	for _, t := range targets {
		if !t.Enabled { // missing targets stay scheduled: EnqueueBackup refuses them while missing, and they resume when they reappear
			continue
		}
		sched, err := parser.Parse(t.Cron)
		if err != nil {
			log.Printf("scheduler: target %d: invalid cron %q: %v", t.ID, t.Cron, err)
			continue
		}
		tid := t.ID
		s.entries[tid] = s.cron.Schedule(sched, cron.FuncJob(func() { s.runScheduled(tid) }))
		s.schedules[tid] = sched
	}
	return nil
}

func (s *Scheduler) runScheduled(targetID int64) {
	t, err := s.st.GetTarget(targetID)
	if err != nil {
		log.Printf("scheduler: target %d: %v", targetID, err)
		return
	}
	if _, err := s.EnqueueBackup(t, TriggerSchedule, s.now()); err != nil && !errors.Is(err, ErrSkipped) {
		log.Printf("scheduler: enqueue target %d: %v", targetID, err)
	}
}

// Upcoming returns the next run of each scheduled target, soonest first.
func (s *Scheduler) Upcoming(n int) []UpcomingRun {
	s.mu.Lock()
	now := s.now().In(s.loc)
	var out []UpcomingRun
	for id, sched := range s.schedules {
		if next := sched.Next(now); !next.IsZero() {
			out = append(out, UpcomingRun{TargetID: id, At: next})
		}
	}
	s.mu.Unlock()
	out = s.skipUnavailable(out)
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].TargetID < out[j].TargetID
	})
	if n >= 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

// skipUnavailable drops runs of missing targets and of targets of revoked
// agents: they stay scheduled (so they resume if they reappear) but would not run.
func (s *Scheduler) skipUnavailable(runs []UpcomingRun) []UpcomingRun {
	targets, err := s.st.ListTargets()
	if err != nil {
		return runs
	}
	agents, err := s.st.ListAgents()
	if err != nil {
		return runs
	}
	revoked := map[int64]bool{}
	for _, a := range agents {
		revoked[a.ID] = a.Revoked
	}
	ok := map[int64]bool{}
	for _, t := range targets {
		ok[t.ID] = !t.Missing && !revoked[t.AgentID]
	}
	kept := runs[:0]
	for _, r := range runs {
		if ok[r.TargetID] {
			kept = append(kept, r)
		}
	}
	return kept
}

// EnqueueBackup creates a pending backup job for t.
func (s *Scheduler) EnqueueBackup(t store.Target, trigger string, now time.Time) (store.Job, error) {
	scheduled := trigger == TriggerSchedule
	if t.Missing {
		return store.Job{}, ErrTargetUnavailable
	}
	if scheduled && !t.Enabled {
		return store.Job{}, ErrSkipped
	}
	s.enqueueMu.Lock() // serialize HasActiveBackup -> CreateJob
	defer s.enqueueMu.Unlock()
	agent, err := s.st.GetAgent(t.AgentID)
	if err != nil {
		return store.Job{}, err
	}
	if agent.Revoked {
		return store.Job{}, ErrTargetUnavailable
	}
	active, err := s.st.HasActiveBackup(t.ID)
	if err != nil {
		return store.Job{}, err
	}
	if active {
		if scheduled {
			return store.Job{}, ErrSkipped
		}
		return store.Job{}, ErrAlreadyRunning
	}
	local := now.In(s.loc)
	tid := t.ID
	return s.st.CreateJob(store.Job{
		Kind:       protocol.JobBackup,
		AgentID:    t.AgentID,
		TargetID:   &tid,
		Connection: t.Connection,
		Database:   t.Database,
		S3Key:      s3store.BuildBackupKey(t.FolderTpl, agent.Name, t.Connection, t.Database, local),
		Meta: map[string]string{
			"server":     agent.Name,
			"connection": t.Connection,
			"db-type":    string(t.DBType),
			"database":   t.Database,
			"created-at": local.Format(time.RFC3339),
		},
		Status:    store.StatusPending,
		Trigger:   trigger,
		CreatedAt: now,
	})
}

// Sweep expires old pending jobs, fails stale running ones and requeues
// unacknowledged claims. Errors are logged.
func (s *Scheduler) Sweep(now time.Time) {
	if _, err := s.st.ExpirePending(now.Add(-s.cfg.PendingExpiry), now.Add(-agentOfflineAfter), now); err != nil {
		log.Printf("scheduler: expire pending: %v", err)
	}
	if _, err := s.st.FailStale(now.Add(-s.cfg.StaleTimeout), now); err != nil {
		log.Printf("scheduler: fail stale: %v", err)
	}
	if _, err := s.st.RequeueUnacked(now.Add(-unackedAfter), now); err != nil {
		log.Printf("scheduler: requeue unacked: %v", err)
	}
}
