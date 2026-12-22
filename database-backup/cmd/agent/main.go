// Command agent is the database backup agent.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/client"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/dbclient"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/loop"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/runner"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("agente encerrado com erro", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv, os.Environ())
	if err != nil {
		return err
	}
	clients := map[string]dbclient.Client{}
	for _, dc := range cfg.Conns {
		c, err := dbclient.New(dc)
		if err != nil {
			return err
		}
		clients[dc.Name] = c
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// After the first signal, restore default handling so a second one kills the process.
	go func() { <-ctx.Done(); stop() }()

	store, err := s3store.New(ctx, cfg.S3)
	if err != nil {
		return err
	}
	r := &runner.Runner{Clients: clients, Store: store}
	slog.Info("agente iniciado", "version", loop.Version, "connections", len(cfg.Conns), "max_concurrent", cfg.MaxConcurrent)
	c, err := client.New(cfg.CentralURL, cfg.Token, cfg.AllowInsecureCentral)
	if err != nil {
		return err
	}
	return loop.Run(ctx, cfg, c, r, clients)
}
