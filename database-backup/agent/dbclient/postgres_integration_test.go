//go:build integration

package dbclient

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/testenv"
)

var pgTargets = []struct {
	name string
	addr func() string
}{
	{"pg14", testenv.PG14},
	{"pg17", testenv.PG17},
	{"pg18", testenv.PG18},
}

func pgConn(t *testing.T, addr, password string) config.DBConn {
	t.Helper()
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(p)
	return config.DBConn{Name: "t", Type: protocol.DBPostgres, Host: h, Port: port, User: "postgres", Password: password}
}

// psql runs sql against db with the test connection and returns trimmed stdout.
func psql(t *testing.T, c config.DBConn, db, sql string) string {
	t.Helper()
	cmd := exec.Command("psql", "-At", "-v", "ON_ERROR_STOP=1", "-h", c.Host, "-p", strconv.Itoa(c.Port), "-U", c.User, "-d", conninfo(db), "-c", sql)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+c.Password)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("psql %q: %v\n%s", sql, err, out)
	}
	return strings.TrimSpace(string(out))
}

func uniqueName(prefix string) string { return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()) }

// newDB creates a database (quoted name) and registers its drop.
func newDB(t *testing.T, c config.DBConn, name string) {
	t.Helper()
	psql(t, c, "postgres", fmt.Sprintf(`CREATE DATABASE "%s"`, name))
	t.Cleanup(func() {
		psql(t, c, "postgres", fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, name))
	})
}

func TestPostgresRoundTrip(t *testing.T) {
	for _, tg := range pgTargets {
		t.Run(tg.name, func(t *testing.T) {
			ctx := context.Background()
			c := pgConn(t, tg.addr(), "secret")
			cl, err := New(c)
			if err != nil {
				t.Fatal(err)
			}
			db := uniqueName("My-App")
			newDB(t, c, db)
			psql(t, c, db, `CREATE TABLE t(id int); INSERT INTO t VALUES (1),(2),(3);
CREATE FUNCTION answer() RETURNS int LANGUAGE sql AS 'SELECT 42'`)

			var dump, stderr bytes.Buffer
			if err := cl.Dump(ctx, db, &dump, &stderr); err != nil {
				t.Fatalf("dump: %v\n%s", err, stderr.String())
			}
			psql(t, c, db, `CREATE TABLE extra(x int)`)

			if err := cl.Recreate(ctx, db); err != nil {
				t.Fatal(err)
			}
			stderr.Reset()
			if err := cl.Restore(ctx, db, &dump, &stderr); err != nil {
				t.Fatalf("restore: %v\n%s", err, stderr.String())
			}
			if got := psql(t, c, db, `SELECT count(*) FROM t`); got != "3" {
				t.Errorf("rows = %s, want 3", got)
			}
			if got := psql(t, c, db, `SELECT answer()`); got != "42" {
				t.Errorf("answer() = %s", got)
			}
			if got := psql(t, c, db, `SELECT to_regclass('public.extra') IS NULL`); got != "t" {
				t.Errorf("table extra should not exist")
			}
			if v, err := cl.Version(ctx); err != nil || v == "" {
				t.Errorf("Version = %q, %v", v, err)
			}
		})
	}
}

func TestPostgresRecreateWithActiveConnection(t *testing.T) {
	for _, tg := range pgTargets {
		t.Run(tg.name, func(t *testing.T) {
			ctx := context.Background()
			c := pgConn(t, tg.addr(), "secret")
			cl, _ := New(c)
			db := uniqueName("Busy-DB")
			newDB(t, c, db)

			// idle session holding a connection to db
			idle := exec.Command("psql", "-h", c.Host, "-p", strconv.Itoa(c.Port), "-U", c.User, "-d", db, "-c", "SELECT pg_sleep(60)")
			idle.Env = append(os.Environ(), "PGPASSWORD="+c.Password)
			if err := idle.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { idle.Process.Kill(); idle.Wait() })
			time.Sleep(time.Second)

			if err := cl.Recreate(ctx, db); err != nil {
				t.Fatalf("recreate with active connection: %v", err)
			}
			if got := psql(t, c, db, `SELECT 1`); got != "1" {
				t.Errorf("db not usable after recreate: %q", got)
			}
		})
	}
}

// An application pool that reconnects immediately must not defeat Recreate.
func TestPostgresRecreateWithReconnectingClients(t *testing.T) {
	for _, tg := range pgTargets {
		t.Run(tg.name, func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			c := pgConn(t, tg.addr(), "secret")
			cl, _ := New(c)
			db := uniqueName("Pool-DB")
			newDB(t, c, db)

			var wg sync.WaitGroup
			t.Cleanup(func() { stop(); wg.Wait() })
			for i := 0; i < 24; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for ctx.Err() == nil {
						cmd := exec.CommandContext(ctx, "psql", "-q", "-h", c.Host, "-p", strconv.Itoa(c.Port), "-U", c.User, "-d", conninfo(db), "-c", "SELECT pg_sleep(0.05)")
						cmd.Env = append(os.Environ(), "PGPASSWORD="+c.Password)
						_ = cmd.Run()
					}
				}()
			}
			time.Sleep(time.Second)
			for i := 0; i < 10; i++ {
				if err := cl.Recreate(context.Background(), db); err != nil {
					t.Fatalf("recreate #%d with reconnecting clients: %v", i, err)
				}
			}
			stop()
			wg.Wait()
			// the database must accept connections again after the recreate
			if got := psql(t, c, db, `SELECT 1`); got != "1" {
				t.Errorf("db not usable after recreate: %q", got)
			}
		})
	}
}

func TestPostgresListDatabases(t *testing.T) {
	for _, tg := range pgTargets {
		t.Run(tg.name, func(t *testing.T) {
			c := pgConn(t, tg.addr(), "secret")
			cl, _ := New(c)
			db := uniqueName("my-app")
			newDB(t, c, db)
			got, err := cl.ListDatabases(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(got, db) {
				t.Errorf("%v missing %s", got, db)
			}
			for _, sys := range []string{"postgres", "template0", "template1"} {
				if slices.Contains(got, sys) {
					t.Errorf("%v contains system db %s", got, sys)
				}
			}
			if !slices.IsSorted(got) {
				t.Errorf("not sorted: %v", got)
			}
		})
	}
}

func TestPostgresDumpBadPassword(t *testing.T) {
	for _, tg := range pgTargets {
		t.Run(tg.name, func(t *testing.T) {
			cl, _ := New(pgConn(t, tg.addr(), "wrong"))
			var out, stderr bytes.Buffer
			err := cl.Dump(context.Background(), "postgres", &out, &stderr)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(stderr.String(), "authentication") {
				t.Errorf("stderr = %q, want authentication", stderr.String())
			}
		})
	}
}

func TestPostgresConninfoLikeName(t *testing.T) {
	for _, tg := range pgTargets {
		t.Run(tg.name, func(t *testing.T) {
			c := pgConn(t, tg.addr(), "secret")
			cl, _ := New(c)
			var out, stderr bytes.Buffer
			err := cl.Dump(context.Background(), "host=127.0.0.2 dbname=x", &out, &stderr)
			if err == nil || !strings.Contains(stderr.String(), "does not exist") {
				t.Errorf("err=%v stderr=%q, want 'does not exist'", err, stderr.String())
			}
			// literal name with quote round-trips through Recreate
			db := uniqueName("it's=odd")
			t.Cleanup(func() {
				psql(t, c, "postgres", fmt.Sprintf(`DROP DATABASE IF EXISTS "%s" WITH (FORCE)`, strings.ReplaceAll(db, `"`, `""`)))
			})
			if err := cl.Recreate(context.Background(), db); err != nil {
				t.Fatal(err)
			}
			if got := psql(t, c, db, `SELECT 1`); got != "1" {
				t.Errorf("got %q", got)
			}
		})
	}
}

func TestPostgresListDatabasesNewlineName(t *testing.T) {
	for _, tg := range pgTargets {
		t.Run(tg.name, func(t *testing.T) {
			c := pgConn(t, tg.addr(), "secret")
			cl, _ := New(c)
			name := "nl\ntemplate0" + uniqueName("")
			newDB(t, c, name)
			dbs, err := cl.ListDatabases(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(dbs, name) || slices.Contains(dbs, "nl") || slices.Contains(dbs, "template0") {
				t.Errorf("dbs = %q", dbs)
			}
		})
	}
}
