package dbclient

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
)

func TestMySQLRejectsOptionLikeName(t *testing.T) {
	cl, err := New(config.DBConn{Type: "mysql", Host: "h", Port: 3306, User: "u"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var b bytes.Buffer
	for name, err := range map[string]error{
		"dump":     cl.Dump(ctx, "--defaults-file=/x", &b, &b),
		"recreate": cl.Recreate(ctx, "-x"),
		"restore":  cl.Restore(ctx, "--help", strings.NewReader(""), io.Discard),
	} {
		if err == nil || !strings.Contains(err.Error(), "must not start with '-'") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestMySQLEnvAllowlist(t *testing.T) {
	t.Setenv("AGENT_TOKEN", "leak")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "leak")
	env := (&mysql{c: config.DBConn{Password: "pw"}}).env()
	if !slices.Contains(env, "MYSQL_PWD=pw") {
		t.Errorf("missing MYSQL_PWD: %v", env)
	}
	for _, e := range env {
		if strings.Contains(e, "leak") {
			t.Errorf("leaked %q", e)
		}
	}
}

func TestMySQLDumpArgs(t *testing.T) {
	m := &mysql{c: config.DBConn{Host: "h", Port: 3306, User: "u"}}
	a := m.dumpArgs("my-app", true)
	if !slices.Contains(a, "--set-gtid-purged=OFF") || a[len(a)-2] != "--" || a[len(a)-1] != "my-app" {
		t.Errorf("args: %v", a)
	}
	if slices.Contains(m.dumpArgs("x", false), "--set-gtid-purged=OFF") {
		t.Error("gtid flag present when unsupported")
	}
	if got := quoteBacktick("a`b"); got != "`a``b`" {
		t.Errorf("quote: %s", got)
	}
}

func TestMySQLRestoreArgs(t *testing.T) {
	m := &mysql{c: config.DBConn{Host: "h", Port: 3306, User: "u"}}
	for _, sandbox := range []bool{false, true} {
		a := m.restoreArgs("my-app", sandbox)
		if a[0] != "--no-defaults" || a[len(a)-2] != "--" || a[len(a)-1] != "my-app" {
			t.Errorf("args: %v", a)
		}
		for _, want := range []string{"--binary-mode", "--local-infile=0"} {
			if !slices.Contains(a, want) {
				t.Errorf("missing %s: %v", want, a)
			}
		}
		if slices.Contains(a, "--sandbox") != sandbox {
			t.Errorf("sandbox=%v args %v", sandbox, a)
		}
	}
	q := m.queryArgs("SELECT 1")
	if q[0] != "--no-defaults" || !slices.Contains(q, "--raw") || !slices.Contains(q, "--local-infile=0") {
		t.Errorf("query args: %v", q)
	}
	if d := m.dumpArgs("x", false); d[0] != "--no-defaults" {
		t.Errorf("dump args: %v", d)
	}
}
