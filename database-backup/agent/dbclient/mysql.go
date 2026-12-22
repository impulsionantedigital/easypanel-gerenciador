package dbclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
)

type mysql struct {
	c config.DBConn

	gtid, sandbox helpCache
}

// helpCache caches a flag-support probe; only definitive results are stored.
type helpCache struct {
	mu   sync.Mutex
	done bool
	val  bool
}

// supports reports whether `tool --help` mentions flag. Detection is
// independent of the caller's context; failures are returned, not cached.
func (h *helpCache) supports(env []string, tool, flag string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.done {
		return h.val, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, "--no-defaults", "--help")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("%s --help: %w", tool, err)
	}
	h.done, h.val = true, bytes.Contains(out, []byte(flag))
	return h.val, nil
}

func (m *mysql) env() []string {
	return append(baseEnv(), "MYSQL_PWD="+m.c.Password)
}

func (m *mysql) connArgs() []string {
	return []string{"--protocol=TCP", "--host=" + m.c.Host, "--port=" + strconv.Itoa(m.c.Port), "--user=" + m.c.User}
}

func (m *mysql) cmd(ctx context.Context, tool string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = m.env()
	return cmd
}

// checkName rejects names that a CLI tool could parse as an option.
func checkName(db string) error {
	if db == "" {
		return fmt.Errorf("empty database name")
	}
	if strings.HasPrefix(db, "-") {
		return fmt.Errorf("invalid database name %q: must not start with '-'", db)
	}
	return nil
}

func quoteBacktick(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

func (m *mysql) queryArgs(sql string) []string {
	args := append([]string{"--no-defaults", "-N", "-B", "--raw", "--local-infile=0", "--connect-timeout=10"}, m.connArgs()...)
	return append(args, "-e", sql)
}

// restoreArgs hardens the client against hostile dump content: no client
// commands (--binary-mode), no LOAD DATA LOCAL, optional --sandbox.
func (m *mysql) restoreArgs(db string, sandbox bool) []string {
	args := []string{"--no-defaults", "--binary-mode", "--local-infile=0", "--connect-timeout=10"}
	if sandbox {
		args = append(args, "--sandbox")
	}
	args = append(args, m.connArgs()...)
	return append(args, "--", db)
}

// query runs sql through mysql -N -B and returns trimmed stdout.
func (m *mysql) query(ctx context.Context, sql string) (string, error) {
	cmd := m.cmd(ctx, "mysql", m.queryArgs(sql)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("mysql: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func (m *mysql) Version(ctx context.Context) (string, error) {
	return m.query(ctx, "SELECT VERSION()")
}

func (m *mysql) ListDatabases(ctx context.Context) ([]string, error) {
	out, err := m.query(ctx, "SELECT schema_name FROM information_schema.schemata WHERE schema_name NOT IN ('mysql','information_schema','performance_schema','sys')")
	if err != nil {
		return nil, err
	}
	var dbs []string
	for _, l := range strings.Split(out, "\n") {
		if l != "" {
			dbs = append(dbs, l)
		}
	}
	sort.Strings(dbs)
	return dbs, nil
}

func (m *mysql) dumpArgs(db string, gtid bool) []string {
	args := []string{"--no-defaults", "--single-transaction", "--routines", "--triggers", "--events"}
	if gtid {
		args = append(args, "--set-gtid-purged=OFF")
	}
	args = append(args, m.connArgs()...)
	return append(args, "--", db)
}

func (m *mysql) Dump(ctx context.Context, db string, w io.Writer, stderr io.Writer) error {
	if err := checkName(db); err != nil {
		return err
	}
	gtid, err := m.gtid.supports(m.env(), "mysqldump", "--set-gtid-purged")
	if err != nil {
		return err
	}
	cmd := m.cmd(ctx, "mysqldump", m.dumpArgs(db, gtid)...)
	cmd.Stdout, cmd.Stderr = w, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("mysqldump: %w", err)
	}
	return nil
}

func (m *mysql) Recreate(ctx context.Context, db string) error {
	if err := checkName(db); err != nil {
		return err
	}
	for _, s := range []string{"DROP DATABASE IF EXISTS " + quoteBacktick(db), "CREATE DATABASE " + quoteBacktick(db)} {
		if _, err := m.query(ctx, s); err != nil {
			return err
		}
	}
	return nil
}

func (m *mysql) Restore(ctx context.Context, db string, r io.Reader, stderr io.Writer) error {
	if err := checkName(db); err != nil {
		return err
	}
	sandbox, err := m.sandbox.supports(m.env(), "mysql", "--sandbox")
	if err != nil {
		return err
	}
	cmd := m.cmd(ctx, "mysql", m.restoreArgs(db, sandbox)...)
	cmd.Stdin, cmd.Stderr = r, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("mysql restore: %w", err)
	}
	return nil
}
