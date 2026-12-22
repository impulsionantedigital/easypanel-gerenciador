package dbclient

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
)

type postgres struct{ c config.DBConn }

func (p *postgres) env() []string {
	return append(baseEnv(), "PGPASSWORD="+p.c.Password, "PGCONNECT_TIMEOUT=10")
}

// conninfo returns db as an escaped conninfo string so libpq never
// interprets the name itself as a connection string.
func conninfo(db string) string {
	return "dbname='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(db) + "'"
}

func (p *postgres) connArgs(db string) []string {
	return []string{"-h", p.c.Host, "-p", strconv.Itoa(p.c.Port), "-U", p.c.User, "-d", conninfo(db)}
}

func (p *postgres) cmd(ctx context.Context, tool string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Env = p.env()
	return cmd
}

// query runs sql through psql -At against db and returns stdout.
func (p *postgres) query(ctx context.Context, db, sql string) (string, error) {
	args := append([]string{"-At", "-v", "ON_ERROR_STOP=1"}, p.connArgs(db)...)
	cmd := p.cmd(ctx, "psql", append(args, "-c", sql)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("psql: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

func quoteIdent(s string) string   { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func quoteLiteral(s string) string { return `'` + strings.ReplaceAll(s, `'`, `''`) + `'` }

func (p *postgres) Version(ctx context.Context) (string, error) {
	return p.query(ctx, "postgres", "SHOW server_version")
}

func (p *postgres) ListDatabases(ctx context.Context) ([]string, error) {
	out, err := p.query(ctx, "postgres",
		"SELECT encode(convert_to(datname,'UTF8'),'hex') FROM pg_database WHERE NOT datistemplate AND datallowconn")
	if err != nil {
		return nil, err
	}
	return decodeNames(out, "postgres", "template0", "template1")
}

func (p *postgres) Dump(ctx context.Context, db string, w io.Writer, stderr io.Writer) error {
	if err := checkName(db); err != nil {
		return err
	}
	args := append([]string{"--no-owner", "--no-privileges"}, p.connArgs(db)...)
	cmd := p.cmd(ctx, "pg_dump", args...)
	hf := &headerFilter{w: w}
	cmd.Stdout, cmd.Stderr = hf, stderr
	runErr := cmd.Run()
	if runErr != nil {
		return fmt.Errorf("pg_dump: %w", runErr)
	}
	return hf.flush()
}

// headerLimit bounds how much of the dump header is buffered for filtering.
const headerLimit = 8 << 10

// unsupportedSet is emitted by pg_dump 17 even for older servers, which reject it on restore.
var unsupportedSet = []byte("SET transaction_timeout = 0;\n")

// headerFilter drops unsupportedSet from the first headerLimit bytes of the
// stream and passes everything after that through untouched.
type headerFilter struct {
	w    io.Writer
	buf  []byte
	done bool
}

func (h *headerFilter) Write(b []byte) (int, error) {
	if h.done {
		return h.w.Write(b)
	}
	h.buf = append(h.buf, b...)
	if len(h.buf) >= headerLimit {
		if err := h.flush(); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func (h *headerFilter) flush() error {
	if h.done {
		return nil
	}
	h.done = true
	out := h.buf
	if bytes.HasPrefix(out, unsupportedSet) {
		out = out[len(unsupportedSet):]
	} else if i := bytes.Index(out, append([]byte("\n"), unsupportedSet...)); i >= 0 {
		out = append(out[:i+1:i+1], out[i+1+len(unsupportedSet):]...)
	}
	h.buf = nil
	_, err := h.w.Write(out)
	return err
}

// Recreate drops and recreates db in one psql session. New connections are
// blocked first (ALLOW_CONNECTIONS false) so reconnecting application pools
// cannot slip in between the terminate and the DROP; DROP ... WITH (FORCE)
// (PostgreSQL 13+) then terminates whatever is left.
func (p *postgres) Recreate(ctx context.Context, db string) error {
	if err := checkName(db); err != nil {
		return err
	}
	script := "SELECT format('ALTER DATABASE %I ALLOW_CONNECTIONS false', datname) FROM pg_database WHERE datname = " + quoteLiteral(db) + " \\gexec\n" +
		"SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = " + quoteLiteral(db) + " AND pid <> pg_backend_pid();\n" +
		"DROP DATABASE IF EXISTS " + quoteIdent(db) + " WITH (FORCE);\n" +
		"CREATE DATABASE " + quoteIdent(db) + ";\n"
	if err := p.script(ctx, script); err != nil {
		// Do not leave the database closed to connections if the drop failed.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = p.script(rctx, "SELECT format('ALTER DATABASE %I ALLOW_CONNECTIONS true', datname) FROM pg_database WHERE datname = "+quoteLiteral(db)+" \\gexec\n")
		return err
	}
	return nil
}

// script feeds sql to a single psql session on the postgres database.
func (p *postgres) script(ctx context.Context, sql string) error {
	args := append([]string{"-q", "-At", "-v", "ON_ERROR_STOP=1"}, p.connArgs("postgres")...)
	cmd := p.cmd(ctx, "psql", args...)
	var errb bytes.Buffer
	cmd.Stdin, cmd.Stderr = strings.NewReader(sql), &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("psql: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return nil
}

func (p *postgres) Restore(ctx context.Context, db string, r io.Reader, stderr io.Writer) error {
	if err := checkName(db); err != nil {
		return err
	}
	args := append([]string{"-q", "-v", "ON_ERROR_STOP=1"}, p.connArgs(db)...)
	cmd := p.cmd(ctx, "psql", args...)
	cmd.Stdin, cmd.Stderr = r, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("psql restore: %w", err)
	}
	return nil
}
