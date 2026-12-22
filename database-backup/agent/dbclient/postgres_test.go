package dbclient

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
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
