package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

func TestHooksShutdownWaitsForRunningHook(t *testing.T) {
	release := make(chan struct{})
	var finished bool
	var mu sync.Mutex
	h := newHooks(context.Background(), func(ctx context.Context, j store.Job) error {
		<-release
		mu.Lock()
		finished = true
		mu.Unlock()
		return nil
	})
	h.wg.Add(1) // the API does this before spawning the hook goroutine
	go func() { defer h.wg.Done(); h.onFinished(store.Job{ID: 1}) }()
	go func() { time.Sleep(50 * time.Millisecond); close(release) }()
	if !h.shutdown(5*time.Second, time.Second) {
		t.Fatal("shutdown reported unfinished hooks")
	}
	mu.Lock()
	defer mu.Unlock()
	if !finished {
		t.Fatal("shutdown returned before the hook finished")
	}
}

func TestHooksShutdownCancelsSlowHook(t *testing.T) {
	h := newHooks(context.Background(), func(ctx context.Context, j store.Job) error {
		<-ctx.Done()
		return ctx.Err()
	})
	h.wg.Add(1)
	go func() { defer h.wg.Done(); h.onFinished(store.Job{ID: 1}) }()
	if !h.shutdown(50*time.Millisecond, time.Second) {
		t.Fatal("hook not stopped after cancel")
	}
}
