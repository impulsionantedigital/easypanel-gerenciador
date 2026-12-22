package dbclient

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

const setLine = "SET transaction_timeout = 0;\n"

func filter(t *testing.T, chunks ...string) string {
	t.Helper()
	var out bytes.Buffer
	h := &headerFilter{w: &out}
	for _, c := range chunks {
		if _, err := h.Write([]byte(c)); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.flush(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestHeaderFilter(t *testing.T) {
	cases := []struct {
		name   string
		chunks []string
		want   string
	}{
		{"no match", []string{"SET a = 1;\nSELECT 1;\n"}, "SET a = 1;\nSELECT 1;\n"},
		{"at start", []string{setLine + "x\n"}, "x\n"},
		{"after newline", []string{"a\n" + setLine + "b\n"}, "a\nb\n"},
		{"split across writes", []string{"a\nSET transaction_", "timeout = 0;", "\nb\n"}, "a\nb\n"},
		{"not at line start", []string{"a\n  x SET transaction_timeout = 0;\nb\n"}, "a\n  x SET transaction_timeout = 0;\nb\n"},
		{"without newline", []string{"SET transaction_timeout = 0;"}, "SET transaction_timeout = 0;"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := filter(t, c.chunks...); got != c.want {
				t.Errorf("got %q want %q", got, c.want)
			}
		})
	}
}

func TestHeaderFilterLargePassthrough(t *testing.T) {
	big := strings.Repeat("INSERT INTO t VALUES (1);\n", 2000) // > 8KB
	in := "-- hdr\n" + setLine + big + setLine
	want := "-- hdr\n" + big + setLine // only header occurrence removed
	if got := filter(t, in[:5000], in[5000:]); got != want {
		t.Errorf("large input mismatch: len got %d want %d", len(got), len(want))
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("boom") }

func TestHeaderFilterWriterError(t *testing.T) {
	h := &headerFilter{w: failWriter{}}
	if _, err := h.Write([]byte("short")); err != nil {
		t.Fatal(err)
	}
	if err := h.flush(); err == nil {
		t.Error("flush should propagate writer error")
	}
	h = &headerFilter{w: failWriter{}}
	if _, err := h.Write([]byte(strings.Repeat("x", headerLimit))); err == nil {
		t.Error("Write crossing limit should propagate writer error")
	}
}

func TestEnvAllowlist(t *testing.T) {
	t.Setenv("PGHOST", "evil")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s3cr3t")
	t.Setenv("PATH", "/usr/bin")
	env := strings.Join((&postgres{c: config.DBConn{Password: "pw"}}).env(), "\n")
	for _, want := range []string{"PGPASSWORD=pw", "PATH=/usr/bin", "PGCONNECT_TIMEOUT=10"} {
		if !strings.Contains(env, want) {
			t.Errorf("env missing %s", want)
		}
	}
	for _, bad := range []string{"PGHOST", "AWS_SECRET_ACCESS_KEY"} {
		if strings.Contains(env, bad) {
			t.Errorf("env leaks %s", bad)
		}
	}
}

func TestConninfo(t *testing.T) {
	if got := conninfo(`a'b\c`); got != `dbname='a\'b\\c'` {
		t.Errorf("got %s", got)
	}
}

// Recreate must block new connections and drop in ONE psql session, so a
// reconnecting app cannot slip in between terminate and drop.
func TestRecreateSingleSessionBlocksConnections(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho CALL >> " + log + "\ncat >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(dir, "psql"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	cl, err := New(config.DBConn{Name: "t", Type: protocol.DBPostgres, Host: "h", Port: 5432, User: "u", Password: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Recreate(context.Background(), `we"ird'db`); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	got := string(b)
	if n := strings.Count(got, "CALL"); n != 1 {
		t.Fatalf("psql invoked %d times, want 1:\n%s", n, got)
	}
	iAllow := strings.Index(got, "ALLOW_CONNECTIONS false")
	iTerm := strings.Index(got, "pg_terminate_backend")
	iDrop := strings.Index(got, `DROP DATABASE IF EXISTS "we""ird'db" WITH (FORCE)`)
	iCreate := strings.Index(got, `CREATE DATABASE "we""ird'db"`)
	if iAllow < 0 || iTerm < iAllow || iDrop < iTerm || iCreate < iDrop {
		t.Fatalf("wrong statement order (%d %d %d %d):\n%s", iAllow, iTerm, iDrop, iCreate, got)
	}
	if !strings.Contains(got, `datname = 'we"ird''db'`) {
		t.Errorf("literal not escaped:\n%s", got)
	}
}
