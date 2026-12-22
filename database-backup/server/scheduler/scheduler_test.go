package scheduler

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

var t0 = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

type fakeS3 struct {
	mu      sync.Mutex
	deleted []string
	delErr  map[string]error
	sizes   map[string]int64 // objects visible to Head
	list    []s3store.Object
	uploads []string
}

func (f *fakeS3) Upload(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, key)
	return 0, nil
}
func (f *fakeS3) Head(ctx context.Context, key string) (map[string]string, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.sizes[key]
	if !ok {
		return nil, 0, s3store.ErrNotFound
	}
	return nil, n, nil
}
func (f *fakeS3) Delete(ctx context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.delErr[key]; err != nil {
		return err
	}
	f.deleted = append(f.deleted, key)
	return nil
}
func (f *fakeS3) ListPrefix(ctx context.Context, prefix string) ([]s3store.Object, error) {
	return f.list, nil
}

type env struct {
	st     *store.Store
	s3     *fakeS3
	sch    *Scheduler
	agent  store.Agent
	target store.Target
	now    time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a, err := st.CreateAgent("srv", []byte("hash"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SyncTargets(a.ID, []protocol.Connection{{Name: "main", Type: protocol.DBPostgres, Databases: []string{"My-App"}}}); err != nil {
		t.Fatal(err)
	}
	ts, _ := st.ListTargets()
	tg := ts[0]
	tg.Enabled, tg.Retention, tg.Cron = true, 2, "0 2 * * *"
	if err := st.UpdateTarget(tg); err != nil {
		t.Fatal(err)
	}
	tg, _ = st.GetTarget(tg.ID)
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{st: st, s3: &fakeS3{sizes: map[string]int64{}}, agent: a, target: tg, now: t0}
	e.sch = New(st, e.s3, loc, Config{
		PendingExpiry: time.Hour, StaleTimeout: 2 * time.Hour, SelfBackupRetention: 2,
		Now: func() time.Time { return e.now },
	})
	return e
}

func TestScheduledSkipsWhenActive(t *testing.T) {
	e := newEnv(t)
	j, err := e.sch.EnqueueBackup(e.target, "schedule", e.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.sch.EnqueueBackup(e.target, "schedule", e.now); !errors.Is(err, ErrSkipped) {
		t.Fatalf("scheduled: %v", err)
	}
	if _, err := e.sch.EnqueueBackup(e.target, "manual", e.now); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("manual: %v", err)
	}
	jobs, _ := e.st.ListJobs(store.JobFilter{})
	if len(jobs) != 1 || jobs[0].ID != j.ID {
		t.Fatalf("jobs=%v", jobs)
	}
}

func TestEnqueueUnavailable(t *testing.T) {
	e := newEnv(t)
	m := e.target
	m.Missing = true
	if _, err := e.sch.EnqueueBackup(m, "manual", e.now); !errors.Is(err, ErrTargetUnavailable) {
		t.Errorf("missing: %v", err)
	}
	d := e.target
	d.Enabled = false
	if _, err := e.sch.EnqueueBackup(d, "schedule", e.now); !errors.Is(err, ErrSkipped) {
		t.Errorf("disabled scheduled: %v", err)
	}
	if _, err := e.sch.EnqueueBackup(d, "manual", e.now); err != nil {
		t.Errorf("disabled manual should work: %v", err)
	}
	e2 := newEnv(t)
	if err := e2.st.RevokeAgentAt(e2.agent.ID, e2.now); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.sch.EnqueueBackup(e2.target, "manual", e2.now); !errors.Is(err, ErrTargetUnavailable) {
		t.Errorf("revoked: %v", err)
	}
}

func TestKeyAndMeta(t *testing.T) {
	e := newEnv(t)
	j, err := e.sch.EnqueueBackup(e.target, "manual", e.now) // 09:00 in Sao Paulo
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^srv/main/My-App/2026-12-22_09-00-00-[0-9a-f]{6}\.sql\.gz$`).MatchString(j.S3Key) {
		t.Errorf("key %q", j.S3Key)
	}
	want := map[string]string{
		"server": "srv", "connection": "main", "db-type": "postgres", "database": "My-App",
		"created-at": "2026-12-22T09:00:00-03:00", "job-id": "1",
	}
	for k, v := range want {
		if j.Meta[k] != v {
			t.Errorf("meta[%s]=%q want %q", k, j.Meta[k], v)
		}
	}
	if j.Status != "pending" || j.Trigger != "manual" || j.Kind != protocol.JobBackup || j.TargetID == nil || *j.TargetID != e.target.ID {
		t.Errorf("job=%+v", j)
	}
}

// finished creates a finished backup job for the target.
func (e *env) finished(t *testing.T, status string, at time.Time) store.Job {
	t.Helper()
	tid := e.target.ID
	j, err := e.st.CreateJob(store.Job{AgentID: e.agent.ID, TargetID: &tid, Kind: protocol.JobBackup,
		Connection: "main", Database: "My-App", S3Key: "k/" + at.Format("150405"), CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ClaimNextJob(e.agent.ID, at); err != nil {
		t.Fatal(err)
	}
	if err := e.st.FinishJob(e.agent.ID, j.ID, protocol.JobFinish{Status: status, SizeBytes: 100, Sha256: "abc"}, at); err != nil {
		t.Fatal(err)
	}
	j, _ = e.st.GetJob(j.ID)
	e.s3.sizes[j.S3Key] = 100
	return j
}

func TestRetention(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	j1 := e.finished(t, "success", t0.Add(1*time.Minute))
	j2 := e.finished(t, "success", t0.Add(2*time.Minute))
	j3 := e.finished(t, "success", t0.Add(3*time.Minute))
	f := e.finished(t, "failed", t0.Add(4*time.Minute))

	if err := e.sch.ApplyRetention(ctx, f); err != nil || len(e.s3.deleted) != 0 {
		t.Fatalf("failed job: err=%v deleted=%v", err, e.s3.deleted)
	}
	if err := e.sch.ApplyRetention(ctx, j3); err != nil {
		t.Fatal(err)
	}
	if len(e.s3.deleted) != 1 || e.s3.deleted[0] != j1.S3Key {
		t.Fatalf("deleted=%v want [%s]", e.s3.deleted, j1.S3Key)
	}
	g1, _ := e.st.GetJob(j1.ID)
	g2, _ := e.st.GetJob(j2.ID)
	g3, _ := e.st.GetJob(j3.ID)
	if g1.DeletedAt == nil || g2.DeletedAt != nil || g3.DeletedAt != nil {
		t.Errorf("deleted_at: %v %v %v", g1.DeletedAt, g2.DeletedAt, g3.DeletedAt)
	}
}

func TestRetentionRequiresVerifiedBackup(t *testing.T) {
	ctx := context.Background()
	cases := map[string]func(e *env, j *store.Job){
		"missing object": func(e *env, j *store.Job) { delete(e.s3.sizes, j.S3Key) },
		"size mismatch":  func(e *env, j *store.Job) { e.s3.sizes[j.S3Key] = 99 },
		"zero size":      func(e *env, j *store.Job) { e.s3.sizes[j.S3Key] = 0; j.SizeBytes = 0 },
		"empty sha":      func(e *env, j *store.Job) { j.Sha256 = "" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.finished(t, "success", t0.Add(1*time.Minute))
			e.finished(t, "success", t0.Add(2*time.Minute))
			j := e.finished(t, "success", t0.Add(3*time.Minute))
			mut(e, &j)
			if err := e.sch.ApplyRetention(ctx, j); err != nil {
				t.Fatal(err)
			}
			if len(e.s3.deleted) != 0 {
				t.Fatalf("deleted %v", e.s3.deleted)
			}
		})
	}
}

func TestRetentionNeverDeletesJustFinished(t *testing.T) {
	e := newEnv(t)
	e.target.Retention = 0 // treated as 1
	tg := e.target
	if err := e.st.UpdateTarget(tg); err != nil {
		t.Fatal(err)
	}
	e.finished(t, "success", t0.Add(5*time.Minute)) // newer than j
	j := e.finished(t, "success", t0.Add(1*time.Minute))
	if err := e.sch.ApplyRetention(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	g, _ := e.st.GetJob(j.ID)
	if g.DeletedAt != nil {
		t.Fatal("just-finished job was deleted")
	}
	for _, k := range e.s3.deleted {
		if k == j.S3Key {
			t.Fatal("deleted object of just-finished job")
		}
	}
}

func TestRetentionDeleteErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	j1 := e.finished(t, "success", t0.Add(1*time.Minute))
	j2 := e.finished(t, "success", t0.Add(2*time.Minute))
	j3 := e.finished(t, "success", t0.Add(3*time.Minute))
	e.finished(t, "success", t0.Add(4*time.Minute))
	e.s3.delErr = map[string]error{j1.S3Key: errors.New("boom"), j2.S3Key: s3store.ErrNotFound}
	last, _ := e.st.GetJob(j3.ID + 1)
	if err := e.sch.ApplyRetention(ctx, last); err != nil {
		t.Fatal(err)
	}
	g1, _ := e.st.GetJob(j1.ID)
	g2, _ := e.st.GetJob(j2.ID)
	if g1.DeletedAt != nil {
		t.Error("job with failing delete must stay unmarked")
	}
	if g2.DeletedAt == nil {
		t.Error("ErrNotFound must still mark deleted")
	}
}

func TestStaleRunningFails(t *testing.T) {
	e := newEnv(t)
	mk := func(name string) store.Job {
		tid := e.target.ID
		j, err := e.st.CreateJob(store.Job{AgentID: e.agent.ID, TargetID: &tid, Kind: protocol.JobBackup,
			Connection: name, Database: "d", CreatedAt: t0})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	old := mk("c1")
	fresh := mk("c2")
	if _, err := e.st.ClaimNextJob(e.agent.ID, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ClaimNextJob(e.agent.ID, t0); err != nil {
		t.Fatal(err)
	}
	for _, j := range []store.Job{old, fresh} {
		if err := e.st.StartJob(e.agent.ID, j.ID, t0); err != nil { // ack
			t.Fatal(err)
		}
	}
	// fresh had activity 1h59 before now; old 2h01 before now
	now := t0.Add(4 * time.Hour)
	if err := e.st.AppendLog(e.agent.ID, fresh.ID, "x", now.Add(-119*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := e.st.AppendLog(e.agent.ID, old.ID, "x", now.Add(-121*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.sch.Sweep(now)
	o, _ := e.st.GetJob(old.ID)
	f, _ := e.st.GetJob(fresh.ID)
	if o.Status != store.StatusFailed {
		t.Errorf("2h01 job status %s", o.Status)
	}
	if f.Status != store.StatusRunning {
		t.Errorf("1h59 job status %s", f.Status)
	}
}

func TestPendingExpires(t *testing.T) {
	e := newEnv(t)
	tid := e.target.ID
	mk := func(at time.Time) store.Job {
		j, err := e.st.CreateJob(store.Job{AgentID: e.agent.ID, TargetID: &tid, Kind: protocol.JobBackup, CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	old := mk(t0.Add(-61 * time.Minute))
	recent := mk(t0.Add(-59 * time.Minute))
	e.sch.Sweep(t0)
	o, _ := e.st.GetJob(old.ID)
	r, _ := e.st.GetJob(recent.ID)
	if o.Status != store.StatusExpired || r.Status != store.StatusPending {
		t.Errorf("old=%s recent=%s", o.Status, r.Status)
	}
}

func TestSweepRequeuesUnacked(t *testing.T) {
	e := newEnv(t)
	tid := e.target.ID
	j, _ := e.st.CreateJob(store.Job{AgentID: e.agent.ID, TargetID: &tid, Kind: protocol.JobBackup, CreatedAt: t0})
	if _, err := e.st.ClaimNextJob(e.agent.ID, t0); err != nil {
		t.Fatal(err)
	}
	e.sch.Sweep(t0.Add(time.Minute))
	if g, _ := e.st.GetJob(j.ID); g.Status != store.StatusRunning {
		t.Fatalf("1min: %s", g.Status)
	}
	e.sch.Sweep(t0.Add(3 * time.Minute))
	if g, _ := e.st.GetJob(j.ID); g.Status != store.StatusPending {
		t.Fatalf("3min: %s", g.Status)
	}
}

func TestStartIdempotentAndStops(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, 2)
	for i := 0; i < 2; i++ {
		go func() { e.sch.Start(ctx); done <- struct{}{} }()
	}
	time.Sleep(100 * time.Millisecond)
	select {
	case <-done: // the second Start is a no-op and returns immediately
	case <-time.After(2 * time.Second):
		t.Fatal("second Start did not return")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not stop after ctx cancel")
	}
}

func TestReloadConcurrentWithUpcoming(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for k := 0; k < 20; k++ {
				if err := e.sch.Reload(); err != nil {
					t.Error(err)
				}
			}
		}()
		go func() {
			defer wg.Done()
			for k := 0; k < 50; k++ {
				e.sch.Upcoming(5)
			}
		}()
	}
	wg.Wait()
}

func TestConcurrentEnqueueSingleJob(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); e.sch.EnqueueBackup(e.target, "manual", e.now) }()
	}
	wg.Wait()
	if jobs, _ := e.st.ListJobs(store.JobFilter{}); len(jobs) != 1 {
		t.Fatalf("%d jobs created", len(jobs))
	}
}

func TestValidateCron(t *testing.T) {
	for _, bad := range []string{"TZ=UTC 0 2 * * *", "CRON_TZ=Asia/Tokyo 0 2 * * *"} {
		if ValidateCron(bad) == nil {
			t.Errorf("%q should be invalid", bad)
		}
	}
	if err := ValidateCron("0 2 * * *"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"bad", "", "0 0 2 * * *"} {
		if ValidateCron(bad) == nil {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestReloadAndUpcoming(t *testing.T) {
	e := newEnv(t)
	// second target, invalid cron; third, disabled
	if err := e.st.SyncTargets(e.agent.ID, []protocol.Connection{{Name: "main", Type: protocol.DBPostgres, Databases: []string{"My-App", "b", "c", "d"}}}); err != nil {
		t.Fatal(err)
	}
	ts, _ := e.st.ListTargets()
	for _, tg := range ts {
		switch tg.Database {
		case "b":
			tg.Enabled, tg.Cron, tg.Retention = true, "not cron", 1
		case "c":
			tg.Enabled, tg.Cron, tg.Retention = false, "0 1 * * *", 1
		case "d":
			tg.Enabled, tg.Cron, tg.Retention = true, "30 2 * * *", 1
		default:
			continue
		}
		if err := e.st.UpdateTarget(tg); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.sch.Reload(); err != nil {
		t.Fatal(err)
	}
	up := e.sch.Upcoming(10)
	if len(up) != 2 {
		t.Fatalf("upcoming=%v", up)
	}
	// now is 09:00 Sao Paulo -> next 02:00 is 2026-12-23 02:00 -03:00 = 05:00 UTC
	if want := time.Date(2026, 12, 23, 5, 0, 0, 0, time.UTC); !up[0].At.Equal(want) || up[0].TargetID != e.target.ID {
		t.Errorf("first=%v want %v", up[0], want)
	}
	if !up[0].At.Before(up[1].At) {
		t.Error("not sorted")
	}
	if got := e.sch.Upcoming(1); len(got) != 1 {
		t.Errorf("limit: %v", got)
	}
}

func TestPruneSelfBackupsSafety(t *testing.T) {
	e := newEnv(t)
	fresh := "_central/2026-12-22.db.gz"
	e.s3.list = []s3store.Object{
		{Key: "_central/2026-12-18.db.gz"}, {Key: "_central/2026-12-19.db.gz"},
		{Key: "_central/zzz"}, {Key: "_central/2099-01-01.db.gz"}, {Key: fresh},
	}
	if err := e.sch.pruneSelfBackups(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, k := range e.s3.deleted {
		got[k] = true
	}
	if got[fresh] || got["_central/zzz"] {
		t.Fatalf("deleted protected key: %v", e.s3.deleted)
	}
	if !got["_central/2026-12-18.db.gz"] || !got["_central/2026-12-19.db.gz"] || got["_central/2099-01-01.db.gz"] {
		t.Fatalf("deleted=%v", e.s3.deleted)
	}
}

func TestRetentionDefinitiveFailureFailsJob(t *testing.T) {
	e := newEnv(t)
	e.finished(t, "success", t0.Add(1*time.Minute))
	e.finished(t, "success", t0.Add(2*time.Minute))
	j := e.finished(t, "success", t0.Add(3*time.Minute))
	delete(e.s3.sizes, j.S3Key)
	if err := e.sch.ApplyRetention(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	g, _ := e.st.GetJob(j.ID)
	if g.Status != store.StatusFailed || !strings.Contains(g.Error, "backup não verificado no S3") {
		t.Errorf("job %s %q", g.Status, g.Error)
	}
	sb, _ := e.st.SuccessfulBackups(e.target.ID)
	for _, b := range sb {
		if b.ID == j.ID {
			t.Error("failed job still in SuccessfulBackups")
		}
	}
	if len(e.s3.deleted) != 0 {
		t.Errorf("deleted %v", e.s3.deleted)
	}
}

type headErrS3 struct{ *fakeS3 }

func (headErrS3) Head(context.Context, string) (map[string]string, int64, error) {
	return nil, 0, errors.New("timeout")
}

func TestRetentionTransientHeadErrorKeepsJob(t *testing.T) {
	e := newEnv(t)
	e.finished(t, "success", t0.Add(1*time.Minute))
	e.finished(t, "success", t0.Add(2*time.Minute))
	j := e.finished(t, "success", t0.Add(3*time.Minute))
	e.sch.s3 = headErrS3{e.s3}
	if err := e.sch.ApplyRetention(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if g, _ := e.st.GetJob(j.ID); g.Status != store.StatusSuccess {
		t.Errorf("status %s", g.Status)
	}
	if len(e.s3.deleted) != 0 {
		t.Errorf("deleted %v", e.s3.deleted)
	}
}

func TestRetentionLegacyUnverifiedNotCounted(t *testing.T) {
	e := newEnv(t) // retention 2
	tid := e.target.ID
	legacy := func(at time.Time) store.Job {
		j, err := e.st.CreateJob(store.Job{AgentID: e.agent.ID, TargetID: &tid, Kind: protocol.JobBackup,
			Connection: "main", Database: "d", S3Key: "legacy/" + at.Format("150405"), CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		e.st.ClaimNextJob(e.agent.ID, at)
		e.st.FinishJob(e.agent.ID, j.ID, protocol.JobFinish{Status: "success"}, at) // no sha/size
		return j
	}
	l1 := legacy(t0.Add(1 * time.Minute))
	l2 := legacy(t0.Add(2 * time.Minute))
	j := e.finished(t, "success", t0.Add(3*time.Minute))
	// only one verified backup exists (j) < keep(2): nothing may be deleted
	if err := e.sch.ApplyRetention(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if len(e.s3.deleted) != 0 {
		t.Fatalf("deleted %v", e.s3.deleted)
	}
	// with a second verified backup, older legacy ones are deleted
	e.finished(t, "success", t0.Add(4*time.Minute))
	_ = l1
	_ = l2
	last, _ := e.st.GetJob(j.ID + 1)
	if err := e.sch.ApplyRetention(context.Background(), last); err != nil {
		t.Fatal(err)
	}
	if len(e.s3.deleted) != 2 {
		t.Fatalf("deleted %v", e.s3.deleted)
	}
}

func TestRetentionCancelledStopsBeforeDelete(t *testing.T) {
	e := newEnv(t)
	j1 := e.finished(t, "success", t0.Add(1*time.Minute))
	e.finished(t, "success", t0.Add(2*time.Minute))
	j3 := e.finished(t, "success", t0.Add(3*time.Minute))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.sch.ApplyRetention(ctx, j3); err == nil {
		t.Fatal("want ctx error")
	}
	g1, _ := e.st.GetJob(j1.ID)
	if len(e.s3.deleted) != 0 || g1.DeletedAt != nil {
		t.Fatalf("deleted=%v", e.s3.deleted)
	}
}

func TestPendingBehindRunningJobDoesNotExpireWhileAgentOnline(t *testing.T) {
	e := newEnv(t)
	tid := e.target.ID
	if err := e.st.TouchAgentAt(e.agent.ID, "v", nil, t0.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	waiting, err := e.st.CreateJob(store.Job{AgentID: e.agent.ID, TargetID: &tid, Kind: protocol.JobBackup, Connection: "main", CreatedAt: t0.Add(-3 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	e.sch.Sweep(t0)
	if j, _ := e.st.GetJob(waiting.ID); j.Status != store.StatusPending {
		t.Fatalf("online agent: status=%s, want pending", j.Status)
	}
	// agent goes silent: now it expires, with finished_at = now
	later := t0.Add(10 * time.Minute)
	e.sch.Sweep(later)
	j, _ := e.st.GetJob(waiting.ID)
	if j.Status != store.StatusExpired || j.FinishedAt == nil || !j.FinishedAt.Equal(later) {
		t.Fatalf("offline agent: %+v", j)
	}
}

func TestMissingTargetResumesAfterReload(t *testing.T) {
	e := newEnv(t)
	if err := e.st.SyncTargets(e.agent.ID, nil); err != nil { // database vanished
		t.Fatal(err)
	}
	if err := e.sch.Reload(); err != nil {
		t.Fatal(err)
	}
	if up := e.sch.Upcoming(10); len(up) != 0 {
		t.Fatalf("missing target in upcoming: %v", up)
	}
	if _, err := e.sch.EnqueueBackup(mustTarget(t, e), TriggerSchedule, t0); !errors.Is(err, ErrTargetUnavailable) {
		t.Fatalf("enqueue missing: %v", err)
	}
	// it reappears without any Reload: the existing entry must fire again
	if err := e.st.SyncTargets(e.agent.ID, []protocol.Connection{{Name: "main", Type: protocol.DBPostgres, Databases: []string{"My-App"}}}); err != nil {
		t.Fatal(err)
	}
	if up := e.sch.Upcoming(10); len(up) != 1 || up[0].TargetID != e.target.ID {
		t.Fatalf("upcoming after reappear: %v", up)
	}
	// and a Reload while it is missing keeps the entry
	if err := e.st.SyncTargets(e.agent.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.sch.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SyncTargets(e.agent.ID, []protocol.Connection{{Name: "main", Type: protocol.DBPostgres, Databases: []string{"My-App"}}}); err != nil {
		t.Fatal(err)
	}
	if up := e.sch.Upcoming(10); len(up) != 1 {
		t.Fatalf("entry dropped by Reload while missing: %v", up)
	}
}

func TestUpcomingSkipsRevokedAgents(t *testing.T) {
	e := newEnv(t)
	if err := e.sch.Reload(); err != nil {
		t.Fatal(err)
	}
	if len(e.sch.Upcoming(10)) != 1 {
		t.Fatal("setup")
	}
	if err := e.st.RevokeAgentAt(e.agent.ID, t0); err != nil {
		t.Fatal(err)
	}
	if up := e.sch.Upcoming(10); len(up) != 0 {
		t.Fatalf("revoked agent in upcoming: %v", up)
	}
}

func mustTarget(t *testing.T, e *env) store.Target {
	t.Helper()
	tg, err := e.st.GetTarget(e.target.ID)
	if err != nil {
		t.Fatal(err)
	}
	return tg
}
