// Command server is the central backup manager: admin API/UI, agent API and scheduler.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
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
	admin, err := auth.NewAdmin(os.Getenv("ADMIN_USER"), os.Getenv("ADMIN_PASSWORD"), os.Getenv("SESSION_SECRET"), time.Now)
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
	schDone := make(chan struct{})
	go func() {
		defer close(schDone)
		sch.Start(ctx)
	}()

	handler := api.NewRouter(api.Deps{
		Store: st, Admin: admin, Scheduler: sch, S3: s3, Web: web.FS,
		PublicURL: os.Getenv("PUBLIC_URL"),
		OnJobFinished: func(j store.Job) {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			if err := sch.ApplyRetention(rctx, j); err != nil {
				slog.Error("retention", "job", j.ID, "err", err)
			}
		},
	})
	srv := &http.Server{
		Addr: getenv("LISTEN_ADDR", ":8080"), Handler: handler,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second,
		IdleTimeout: 120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("server started", "addr", srv.Addr, "data_dir", dataDir, "tz", loc.String())

	select {
	case err := <-errc:
		stop()
		<-schDone
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err = srv.Shutdown(sctx)
	<-schDone
	return err
}
