//go:build integration

package dbclient

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/testenv"
)

var myTargets = []struct {
	name string
	addr func() string
}{
	{"mysql8", testenv.MySQL8},
	{"mariadb", testenv.MariaDB},
}

func myConn(t *testing.T, addr, password string) config.DBConn {
	t.Helper()
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(p)
	return config.DBConn{Name: "t", Type: protocol.DBMySQL, Host: h, Port: port, User: "root", Password: password}
}

// mysqlExec runs sql against the server (optionally within db) and returns trimmed stdout.
func mysqlExec(t *testing.T, c config.DBConn, db, sql string) string {
	t.Helper()
	args := []string{"-N", "-B", "--protocol=TCP", "--host=" + c.Host, "--port=" + strconv.Itoa(c.Port), "--user=" + c.User}
	if db != "" {
		args = append(args, "--database="+db)
	}
	cmd := exec.Command("mysql", append(args, "-e", sql)...)
	cmd.Env = append(os.Environ(), "MYSQL_PWD="+c.Password)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mysql %q: %v\n%s", sql, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newMyDB(t *testing.T, c config.DBConn, name string) {
	t.Helper()
	mysqlExec(t, c, "", "CREATE DATABASE "+quoteBacktick(name))
	t.Cleanup(func() { mysqlExec(t, c, "", "DROP DATABASE IF EXISTS "+quoteBacktick(name)) })
}

func TestMySQLRoundTrip(t *testing.T) {
	for _, tg := range myTargets {
		t.Run(tg.name, func(t *testing.T) {
			ctx := context.Background()
			c := myConn(t, tg.addr(), "secret")
			cl, err := New(c)
			if err != nil {
				t.Fatal(err)
			}
			db := uniqueName("My-App")
			newMyDB(t, c, db)
			mysqlExec(t, c, db, "CREATE TABLE t(id int); INSERT INTO t VALUES (1),(2),(3); "+
				"CREATE TABLE log(n int); "+
				"CREATE TRIGGER trg AFTER INSERT ON t FOR EACH ROW INSERT INTO log VALUES (NEW.id); "+
				"CREATE PROCEDURE answer() SELECT 42; "+
				"CREATE EVENT ev ON SCHEDULE EVERY 1 DAY DISABLE DO INSERT INTO log VALUES (0)")

			var dump, stderr bytes.Buffer
			if err := cl.Dump(ctx, db, &dump, &stderr); err != nil {
				t.Fatalf("dump: %v\n%s", err, stderr.String())
			}
			mysqlExec(t, c, db, "CREATE TABLE extra(id int)")

			if err := cl.Recreate(ctx, db); err != nil {
				t.Fatal(err)
			}
			stderr.Reset()
			if err := cl.Restore(ctx, db, bytes.NewReader(dump.Bytes()), &stderr); err != nil {
				t.Fatalf("restore: %v\n%s", err, stderr.String())
			}
			check := func(db string) {
				t.Helper()
				q := func(sql string) string { return mysqlExec(t, c, db, sql) }
				if got := q("SELECT COUNT(*) FROM t"); got != "3" {
					t.Errorf("rows = %s", got)
				}
				if got := q("SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema=DATABASE() AND trigger_name='trg'"); got != "1" {
					t.Errorf("trigger count = %s", got)
				}
				if got := q("SELECT COUNT(*) FROM information_schema.events WHERE event_schema=DATABASE() AND event_name='ev'"); got != "1" {
					t.Errorf("event count = %s", got)
				}
				if got := q("SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema=DATABASE() AND routine_name='answer'"); got != "1" {
					t.Errorf("routine count = %s", got)
				}
			}
			check(db)
			if got := mysqlExec(t, c, db, "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name='extra'"); got != "0" {
				t.Errorf("extra table survived restore")
			}

			cp := uniqueName("My-App-copy")
			newMyDB(t, c, cp)
			stderr.Reset()
			if err := cl.Restore(ctx, cp, bytes.NewReader(dump.Bytes()), &stderr); err != nil {
				t.Fatalf("restore copy: %v\n%s", err, stderr.String())
			}
			check(cp)

			if v, err := cl.Version(ctx); err != nil || v == "" {
				t.Errorf("version %q %v", v, err)
			}
		})
	}
}

func TestMySQLListDatabases(t *testing.T) {
	for _, tg := range myTargets {
		t.Run(tg.name, func(t *testing.T) {
			c := myConn(t, tg.addr(), "secret")
			cl, _ := New(c)
			db := uniqueName("My-List")
			newMyDB(t, c, db)
			dbs, err := cl.ListDatabases(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(dbs, db) {
				t.Errorf("%s missing from %v", db, dbs)
			}
			for _, sys := range []string{"mysql", "information_schema", "performance_schema", "sys"} {
				if slices.Contains(dbs, sys) {
					t.Errorf("system db %s listed", sys)
				}
			}
			if !slices.IsSorted(dbs) {
				t.Errorf("not sorted: %v", dbs)
			}
		})
	}
}

func TestMySQLDumpBadPassword(t *testing.T) {
	for _, tg := range myTargets {
		t.Run(tg.name, func(t *testing.T) {
			c := myConn(t, tg.addr(), "wrong")
			cl, _ := New(c)
			var out, stderr bytes.Buffer
			err := cl.Dump(context.Background(), "whatever", &out, &stderr)
			if err == nil || !strings.Contains(err.Error(), "exit status") {
				t.Errorf("err = %v", err)
			}
			if !strings.Contains(stderr.String(), "Access denied") {
				t.Errorf("stderr = %q", stderr.String())
			}
		})
	}
}

func TestMySQLRestoreIgnoresClientCommands(t *testing.T) {
	for _, tg := range myTargets {
		t.Run(tg.name, func(t *testing.T) {
			c := myConn(t, tg.addr(), "secret")
			cl, _ := New(c)
			db := uniqueName("My-Evil")
			newMyDB(t, c, db)
			f1 := "/tmp/pwned-bang-" + uniqueName("x")
			f2 := "/tmp/pwned-system-" + uniqueName("x")
			t.Cleanup(func() { os.Remove(f1); os.Remove(f2) })
			dump := "\\! touch " + f1 + "\nsystem touch " + f2 + "\nCREATE TABLE ok(id int);\n"
			var stderr bytes.Buffer
			_ = cl.Restore(context.Background(), db, strings.NewReader(dump), &stderr) // may error or ignore
			for _, f := range []string{f1, f2} {
				if _, err := os.Stat(f); err == nil {
					t.Errorf("client command executed: %s created", f)
				}
			}
		})
	}
}

func TestMySQLListDatabasesNewlineName(t *testing.T) {
	for _, tg := range myTargets {
		t.Run(tg.name, func(t *testing.T) {
			c := myConn(t, tg.addr(), "secret")
			cl, _ := New(c)
			name := "nl\nmysql" + uniqueName("")
			mysqlExec(t, c, "", "CREATE DATABASE "+quoteBacktick(name))
			t.Cleanup(func() { mysqlExec(t, c, "", "DROP DATABASE IF EXISTS "+quoteBacktick(name)) })
			dbs, err := cl.ListDatabases(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(dbs, name) || slices.Contains(dbs, "nl") || slices.Contains(dbs, "mysql") {
				t.Errorf("dbs = %q", dbs)
			}
		})
	}
}
