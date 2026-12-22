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

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
)

type mysql struct {
	c config.DBConn

	gtidOnce sync.Once
	gtid     bool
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

// query runs sql through mysql -N -B and returns trimmed stdout.
func (m *mysql) query(ctx context.Context, sql string) (string, error) {
	args := append([]string{"-N", "-B", "--connect-timeout=10"}, m.connArgs()...)
	cmd := m.cmd(ctx, "mysql", append(args, "-e", sql)...)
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

// supportsGTIDPurged reports (once) whether the local mysqldump knows
// --set-gtid-purged; the MariaDB client does not.
func (m *mysql) supportsGTIDPurged(ctx context.Context) bool {
	m.gtidOnce.Do(func() {
		out, err := m.cmd(ctx, "mysqldump", "--help").Output()
		m.gtid = err == nil && bytes.Contains(out, []byte("--set-gtid-purged"))
	})
	return m.gtid
}

func (m *mysql) dumpArgs(db string, gtid bool) []string {
	args := []string{"--single-transaction", "--routines", "--triggers", "--events"}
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
	cmd := m.cmd(ctx, "mysqldump", m.dumpArgs(db, m.supportsGTIDPurged(ctx))...)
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
	args := append([]string{"--connect-timeout=10"}, m.connArgs()...)
	cmd := m.cmd(ctx, "mysql", append(args, "--", db)...)
	cmd.Stdin, cmd.Stderr = r, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("mysql restore: %w", err)
	}
	return nil
}
