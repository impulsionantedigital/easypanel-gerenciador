// Command server is the central backup manager: admin API/UI, agent API and scheduler.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/api"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/auth"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/scheduler"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/web"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func envDuration(k, def string) (time.Duration, error) {
	d, err := time.ParseDuration(getenv(k, def))
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s inválido: use uma duração positiva como %q", k, def)
	}
	return d, nil
}

func run() error {
	loc := time.UTC
	if tz := os.Getenv("TZ"); tz != "" {
		l, err := time.LoadLocation(tz)
		if err != nil {
			return fmt.Errorf("TZ inválido %q: %w", tz, err)
		}
		loc = l
	}
	pending, err := envDuration("JOB_PENDING_EXPIRY", "1h")
	if err != nil {
		return err
	}
	stale, err := envDuration("JOB_STALE_TIMEOUT", "2h")
	if err != nil {
		return err
	}
	selfCron := getenv("SELF_BACKUP_CRON", "0 3 * * *")
	if err := scheduler.ValidateCron(selfCron); err != nil {
		return fmt.Errorf("SELF_BACKUP_CRON inválido: %w", err)
	}
	selfRet, err := strconv.Atoi(getenv("SELF_BACKUP_RETENTION", "14"))
	if err != nil || selfRet < 1 {
		return errors.New("SELF_BACKUP_RETENTION inválido: use um inteiro >= 1")
	}
	trustProxy, err := strconv.ParseBool(getenv("TRUST_PROXY", "true"))
	if err != nil {
		return errors.New("TRUST_PROXY inválido: use true ou false")
	}
	admin, err := auth.NewAdmin(os.Getenv("ADMIN_USER"), os.Getenv("ADMIN_PASSWORD"), os.Getenv("SESSION_SECRET"), trustProxy, time.Now)
	if err != nil {
		return err
	}
	s3cfg, err := s3store.ConfigFromEnv()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	s3, err := s3store.New(ctx, s3cfg)
	if err != nil {
		return fmt.Errorf("s3: %w", err)
	}
	dataDir := getenv("DATA_DIR", "/data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("DATA_DIR: %w", err)
	}
	st, err := store.Open(filepath.Join(dataDir, "backup.db"))
	if err != nil {
		return fmt.Errorf("abrir banco: %w", err)
	}
	defer st.Close()

	sch := scheduler.New(st, s3, loc, scheduler.Config{
		PendingExpiry: pending, StaleTimeout: stale,
		SelfBackupCron: selfCron, SelfBackupRetention: selfRet,
	})
	if err := sch.Reload(); err != nil {
		return fmt.Errorf("scheduler: %w", err)
	}
	schCtx, schCancel := context.WithCancel(context.Background())
	defer schCancel()
	schDone := make(chan struct{})
	go func() {
		defer close(schDone)
		sch.Start(schCtx)
	}()

	hooks := newHooks(context.Background(), sch.ApplyRetention)
	handler := api.NewRouter(api.Deps{
		Store: st, Admin: admin, Scheduler: sch, S3: s3, Web: web.FS,
		PublicURL: os.Getenv("PUBLIC_URL"), TZName: tzName(loc), Hooks: &hooks.wg,
		OnJobFinished: hooks.onFinished,
	})
	// baseCtx is the parent of every request context: cancelling it at shutdown
	// makes the agent long-polls return at once.
	baseCtx, baseCancel := context.WithCancel(context.Background())
	defer baseCancel()
	srv := &http.Server{
		Addr: getenv("LISTEN_ADDR", ":8080"), Handler: handler,
		BaseContext:       func(net.Listener) context.Context { return baseCtx },
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second,
		IdleTimeout: 120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("server started", "addr", srv.Addr, "data_dir", dataDir, "tz", loc.String())

	var runErr error
	select {
	case runErr = <-errc:
	case <-ctx.Done():
		slog.Info("shutting down")
		baseCancel() // release long-polls
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := srv.Shutdown(sctx); err != nil {
			runErr = err
			srv.Close() // handlers must not outlive the hooks/store shutdown below
		}
		cancel()
	}
	// HTTP is stopped; now the scheduler, then in-flight finish hooks, and only
	// then (deferred) the store.
	schCancel()
	<-schDone
	hooks.shutdown(60*time.Second, 5*time.Second)
	return runErr
}

// hooks runs the post-finish retention work and lets shutdown wait for it.
type hooks struct {
	wg     sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
	apply  func(context.Context, store.Job) error
}

func newHooks(parent context.Context, apply func(context.Context, store.Job) error) *hooks {
	ctx, cancel := context.WithCancel(parent)
	return &hooks{ctx: ctx, cancel: cancel, apply: apply}
}

// onFinished is called by the API in its own goroutine (already counted in wg).
func (h *hooks) onFinished(j store.Job) {
	rctx, cancel := context.WithTimeout(h.ctx, 5*time.Minute)
	defer cancel()
	if err := h.apply(rctx, j); err != nil {
		slog.Error("retention", "job", j.ID, "err", err)
	}
}

// shutdown waits up to grace for running hooks; then it cancels them (they stop
// before the next S3 delete) and waits up to cancelWait more. It reports
// whether every hook finished.
func (h *hooks) shutdown(grace, cancelWait time.Duration) bool {
	done := make(chan struct{})
	go func() { h.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(grace):
	}
	slog.Warn("shutdown: cancelling in-flight retention")
	h.cancel()
	select {
	case <-done:
		return true
	case <-time.After(cancelWait):
		slog.Error("shutdown: retention did not stop in time")
		return false
	}
}

// tzName is the IANA name exposed to the UI; anything that is not a loadable
// IANA name (e.g. "Local") falls back to UTC.
func tzName(loc *time.Location) string {
	name := loc.String()
	if name == "Local" {
		if _, off := time.Now().In(loc).Zone(); off == 0 {
			return "UTC"
		}
		slog.Warn("TZ deve ser um nome IANA (ex.: America/Sao_Paulo); usando UTC na interface")
		return "UTC"
	}
	if _, err := time.LoadLocation(name); err != nil {
		slog.Warn("TZ deve ser um nome IANA (ex.: America/Sao_Paulo); usando UTC na interface", "tz", name)
		return "UTC"
	}
	return name
}
