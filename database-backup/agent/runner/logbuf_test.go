package runner

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

type sinkRec struct {
	mu    sync.Mutex
	calls []string
}

func (s *sinkRec) sink(_ context.Context, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, text)
	return nil
}

func (s *sinkRec) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func TestLogBufferHeartbeat(t *testing.T) {
	rec := &sinkRec{}
	lb := NewLogBuffer(rec.sink, 10*time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	n := len(rec.snapshot())
	lb.Close()
	if n < 3 {
		t.Fatalf("expected >=3 heartbeat calls in 50ms, got %d", n)
	}
	for _, c := range rec.snapshot() {
		if c != "" {
			t.Fatalf("heartbeat should be empty text, got %q", c)
		}
	}
}

func TestLogBufferFlushAndClose(t *testing.T) {
	rec := &sinkRec{}
	lb := NewLogBuffer(rec.sink, time.Hour)
	lb.Write([]byte("um "))
	lb.Write([]byte("dois"))
	lb.Flush()
	lb.Write([]byte("três"))
	lb.Close()
	lb.Close() // idempotent
	got := strings.Join(rec.snapshot(), "|")
	if got != "um dois|três" {
		t.Fatalf("got %q", got)
	}
}

func TestLogBufferWriteAfterCloseDoesNotPanic(t *testing.T) {
	rec := &sinkRec{}
	lb := NewLogBuffer(rec.sink, time.Hour)
	lb.Close()
	if _, err := lb.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
}

func TestLogBufferTruncates(t *testing.T) {
	rec := &sinkRec{}
	lb := NewLogBuffer(rec.sink, time.Hour)
	chunk := strings.Repeat("a", 600<<10)
	lb.Write([]byte(chunk))
	lb.Write([]byte(chunk))
	lb.Write([]byte(chunk))
	lb.Flush()
	lb.Write([]byte("depois"))
	lb.Close()
	calls := rec.snapshot()
	if len(calls) != 2 {
		t.Fatalf("calls: %d", len(calls))
	}
	if len(calls[0]) > maxPending+len(truncMarker) || strings.Count(calls[0], "[log truncado]") != 1 {
		t.Fatalf("bad truncation: len=%d", len(calls[0]))
	}
	if calls[1] != "depois" {
		t.Fatalf("after flush: %q", calls[1])
	}
}

func TestLogBufferPanickingSink(t *testing.T) {
	lb := NewLogBuffer(func(context.Context, string) error { panic("sink") }, 5*time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	lb.Write([]byte("x"))
	lb.Close()
}
