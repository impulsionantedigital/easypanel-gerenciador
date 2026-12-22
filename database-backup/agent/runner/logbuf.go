// Package runner executes backup and restore jobs on the agent.
package runner

import (
	"bytes"
	"context"
	"sync"
	"time"
)

// LogSink delivers a chunk of log text to the central server. An empty text is
// a liveness signal.
type LogSink func(ctx context.Context, text string) error

// sinkTimeout bounds a single sink call so a stuck central cannot block jobs forever.
const sinkTimeout = 20 * time.Second

// LogBuffer is an io.Writer that batches text and sends it to a LogSink every
// `every`, even when there is no new text (empty heartbeat), and on Close.
type LogBuffer struct {
	sink LogSink

	mu     sync.Mutex // protects buf and closed
	buf    bytes.Buffer
	closed bool

	sendMu sync.Mutex // serialises sink calls so chunks keep their order

	stop chan struct{}
	done chan struct{}
}

func NewLogBuffer(sink LogSink, every time.Duration) *LogBuffer {
	lb := &LogBuffer{sink: sink, stop: make(chan struct{}), done: make(chan struct{})}
	go lb.loop(every)
	return lb
}

func (l *LogBuffer) loop(every time.Duration) {
	defer close(l.done)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			l.Flush()
		case <-l.stop:
			return
		}
	}
}

// Write never fails; text written after Close is dropped.
func (l *LogBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.closed {
		l.buf.Write(p)
	}
	return len(p), nil
}

// Flush sends the pending text (or "" when there is none) to the sink.
func (l *LogBuffer) Flush() {
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	l.mu.Lock()
	text := l.buf.String()
	l.buf.Reset()
	l.mu.Unlock()
	l.deliver(text)
}

func (l *LogBuffer) deliver(text string) {
	ctx, cancel := context.WithTimeout(context.Background(), sinkTimeout)
	defer cancel()
	_ = l.sink(ctx, text) // log delivery is best effort
}

// Close stops the periodic loop and sends any remaining text. Idempotent.
func (l *LogBuffer) Close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	l.mu.Unlock()
	close(l.stop)
	<-l.done

	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	l.mu.Lock()
	text := l.buf.String()
	l.buf.Reset()
	l.mu.Unlock()
	if text != "" {
		l.deliver(text)
	}
}
