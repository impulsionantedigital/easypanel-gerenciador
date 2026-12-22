// Package loop is the agent's main loop: heartbeat, job polling and execution.
package loop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/client"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/dbclient"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/runner"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

// Version is the agent version reported in heartbeats (overridable via -ldflags).
var Version = "0.1.0"

// JobRunner executes a job; *runner.Runner implements it.
type JobRunner interface {
	Run(ctx context.Context, job protocol.Job, log runner.LogSink) protocol.JobFinish
}

// Loop holds the agent loop state; the durations are fields so tests can shrink them.
type Loop struct {
	Cfg     config.Config
	Client  *client.Client
	Runner  JobRunner
	Clients map[string]dbclient.Client

	HeartbeatEvery   time.Duration // default 60s
	InventoryTimeout time.Duration // per connection, default 20s
	BackoffMin       time.Duration // default 1s
	BackoffMax       time.Duration // default 30s
	UnauthorizedWait time.Duration // default 60s
	IdlePause        time.Duration // pause after an empty poll, default 1s
	FinishTimeout    time.Duration // shutdown Finish, default 5s
	FinishRetryWait  time.Duration // default 2s

	mu      sync.Mutex
	running int
	busy    map[string]bool
	queue   map[string][]protocol.Job
	queued  int
	wake    chan struct{}
	wg      sync.WaitGroup
}

// Run runs the loop with default intervals until ctx is cancelled.
func Run(ctx context.Context, cfg config.Config, c *client.Client, r JobRunner, clients map[string]dbclient.Client) error {
	l := &Loop{Cfg: cfg, Client: c, Runner: r, Clients: clients}
	return l.Run(ctx)
}

func def(d *time.Duration, v time.Duration) {
	if *d <= 0 {
		*d = v
	}
}

// Run blocks until ctx is cancelled and all workers have exited.
func (l *Loop) Run(ctx context.Context) error {
	def(&l.HeartbeatEvery, 60*time.Second)
	def(&l.InventoryTimeout, 20*time.Second)
	def(&l.BackoffMin, time.Second)
	def(&l.BackoffMax, 30*time.Second)
	def(&l.UnauthorizedWait, 60*time.Second)
	def(&l.IdlePause, time.Second)
	def(&l.FinishTimeout, 5*time.Second)
	def(&l.FinishRetryWait, 2*time.Second)
	max := l.Cfg.MaxConcurrent
	if max < 1 {
		max = 1
	}
	l.busy = map[string]bool{}
	l.queue = map[string][]protocol.Job{}
	l.wake = make(chan struct{}, 1)

	var hb sync.WaitGroup
	hb.Add(1)
	go func() {
		defer hb.Done()
		l.heartbeatLoop(ctx)
	}()

	l.poll(ctx, max)

	l.wg.Wait()
	hb.Wait()
	// Jobs fetched but never started: report them as failed.
	l.mu.Lock()
	var left []protocol.Job
	for _, q := range l.queue {
		left = append(left, q...)
	}
	l.queue = map[string][]protocol.Job{}
	l.mu.Unlock()
	for _, j := range left {
		l.finish(j.ID, protocol.JobFinish{Status: protocol.StatusFailed, Error: "agente encerrado"}, true)
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (l *Loop) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(l.HeartbeatEvery)
	defer t.Stop()
	for {
		hb := l.inventory(ctx)
		if ctx.Err() != nil {
			return
		}
		if err := l.Client.Heartbeat(ctx, hb); err != nil && ctx.Err() == nil {
			if errors.Is(err, client.ErrUnauthorized) {
				slog.Error("heartbeat rejeitado: token inválido")
			} else {
				slog.Warn("falha no heartbeat", "error", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (l *Loop) inventory(ctx context.Context) protocol.Heartbeat {
	hb := protocol.Heartbeat{AgentVersion: Version, Connections: []protocol.Connection{}}
	for _, dc := range l.Cfg.Conns {
		conn := protocol.Connection{Name: dc.Name, Type: dc.Type, Databases: []string{}}
		cl, ok := l.Clients[dc.Name]
		if !ok {
			conn.Error = "cliente não configurado"
			hb.Connections = append(hb.Connections, conn)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, l.InventoryTimeout)
		ver, err := cl.Version(cctx)
		var dbs []string
		if err == nil {
			dbs, err = cl.ListDatabases(cctx)
		}
		cancel()
		if err != nil {
			conn.Error = scrub(err.Error(), dc.Password)
			slog.Warn("falha ao consultar conexão", "connection", dc.Name, "error", conn.Error)
		} else {
			conn.ServerVersion = ver
			conn.Databases = filterDBs(dc.Databases, dbs)
		}
		hb.Connections = append(hb.Connections, conn)
	}
	return hb
}

func scrub(msg, secret string) string {
	if secret != "" {
		msg = strings.ReplaceAll(msg, secret, "***")
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// filterDBs applies the DATABASES setting: "*" keeps everything discovered;
// otherwise the configured names (in configured order) that exist.
func filterDBs(configured, discovered []string) []string {
	out := []string{}
	for _, c := range configured {
		if c == "*" {
			return append(out[:0], discovered...)
		}
	}
	have := map[string]bool{}
	for _, d := range discovered {
		have[d] = true
	}
	for _, c := range configured {
		if have[c] {
			out = append(out, c)
		}
	}
	return out
}

func (l *Loop) notify() {
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

// canPoll reports whether a global slot is free (and the local queue is not full).
func (l *Loop) canPoll(max int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running < max && l.queued < max
}

func (l *Loop) poll(ctx context.Context, max int) {
	backoff := l.BackoffMin
	for ctx.Err() == nil {
		if !l.canPoll(max) {
			select {
			case <-ctx.Done():
				return
			case <-l.wake:
			}
			continue
		}
		job, err := l.Client.NextJob(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, client.ErrUnauthorized):
			slog.Error("token inválido; nova tentativa em breve", "retry_in", l.UnauthorizedWait)
			if !sleep(ctx, l.UnauthorizedWait) {
				return
			}
		case err != nil:
			slog.Warn("falha ao buscar job", "error", err, "retry_in", backoff)
			if !sleep(ctx, backoff) {
				return
			}
			if backoff *= 2; backoff > l.BackoffMax {
				backoff = l.BackoffMax
			}
		case job == nil:
			backoff = l.BackoffMin
			if !sleep(ctx, l.IdlePause) {
				return
			}
		default:
			backoff = l.BackoffMin
			l.dispatch(ctx, *job)
		}
	}
}

func (l *Loop) dispatch(ctx context.Context, job protocol.Job) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy[job.Connection] {
		l.queue[job.Connection] = append(l.queue[job.Connection], job)
		l.queued++
		return
	}
	l.startLocked(ctx, job)
}

func (l *Loop) startLocked(ctx context.Context, job protocol.Job) {
	l.busy[job.Connection] = true
	l.running++
	l.wg.Add(1)
	go l.worker(ctx, job)
}

func (l *Loop) worker(ctx context.Context, job protocol.Job) {
	defer l.wg.Done()
	l.execute(ctx, job)

	l.mu.Lock()
	l.running--
	l.busy[job.Connection] = false
	if q := l.queue[job.Connection]; len(q) > 0 && ctx.Err() == nil {
		next := q[0]
		l.queue[job.Connection] = q[1:]
		l.queued--
		l.startLocked(ctx, next)
	}
	l.mu.Unlock()
	l.notify()
}

func (l *Loop) execute(ctx context.Context, job protocol.Job) {
	slog.Info("job iniciado", "job", job.ID, "kind", job.Kind, "connection", job.Connection, "database", job.Database)
	if err := l.Client.Start(ctx, job.ID); err != nil && ctx.Err() == nil {
		slog.Warn("falha ao notificar início do job", "job", job.ID, "error", err)
	}
	sink := func(c context.Context, text string) error { return l.Client.Log(c, job.ID, text) }
	fin := l.Runner.Run(ctx, job, sink)
	shutdown := ctx.Err() != nil
	if shutdown {
		fin = protocol.JobFinish{Status: protocol.StatusFailed, Error: "agente encerrado"}
	}
	slog.Info("job finalizado", "job", job.ID, "status", fin.Status)
	l.finish(job.ID, fin, shutdown)
}

// finish reports the outcome with retries, on a context independent of the
// (possibly cancelled) main one.
func (l *Loop) finish(id int64, fin protocol.JobFinish, shutdown bool) {
	timeout := 30 * time.Second
	attempts := 3
	if shutdown {
		timeout, attempts = l.FinishTimeout, 1
	}
	var err error
	for i := 0; i < attempts; i++ {
		fctx, cancel := context.WithTimeout(context.Background(), timeout)
		err = l.Client.Finish(fctx, id, fin)
		cancel()
		if err == nil {
			return
		}
		time.Sleep(l.FinishRetryWait)
	}
	slog.Error("falha ao enviar resultado do job", "job", id, "error", fmt.Sprint(err))
}
