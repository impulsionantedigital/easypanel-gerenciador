// Package dbclient wraps the database CLI tools (pg_dump/psql, mysqldump/mysql)
// used by the agent to dump and restore databases.
package dbclient

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"unicode"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

// Client operates on one database server connection.
type Client interface {
	Version(ctx context.Context) (string, error)
	// ListDatabases returns user databases (no system databases), sorted.
	ListDatabases(ctx context.Context) ([]string, error)
	Dump(ctx context.Context, db string, w io.Writer, stderr io.Writer) error
	// Recreate terminates connections, drops the database if it exists and creates it again.
	Recreate(ctx context.Context, db string) error
	Restore(ctx context.Context, db string, r io.Reader, stderr io.Writer) error
}

// New returns the client matching c.Type.
func New(c config.DBConn) (Client, error) {
	switch c.Type {
	case protocol.DBPostgres:
		return &postgres{c: c}, nil
	case protocol.DBMySQL:
		return &mysql{c: c}, nil
	default:
		return nil, fmt.Errorf("unknown database type %q", c.Type)
	}
}

// baseEnv returns the allowlisted subset of the agent environment that child
// processes may inherit; tool-specific variables are appended by callers.
func baseEnv() []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// checkName rejects database names that are empty, could be parsed as a CLI
// option, or contain control characters (which break line-based parsing).
func checkName(db string) error {
	if db == "" {
		return fmt.Errorf("empty database name")
	}
	if strings.HasPrefix(db, "-") {
		return fmt.Errorf("invalid database name %q: must not start with '-'", db)
	}
	for _, r := range db {
		if unicode.IsControl(r) {
			return fmt.Errorf("invalid database name %q: must not contain control characters", db)
		}
	}
	return nil
}

// decodeNames decodes one hex-encoded name per line, drops excluded names
// and returns the rest sorted.
func decodeNames(out string, exclude ...string) ([]string, error) {
	var dbs []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		b, err := hex.DecodeString(l)
		if err != nil {
			return nil, fmt.Errorf("decode database name %q: %w", l, err)
		}
		name := string(b)
		skip := false
		for _, e := range exclude {
			if name == e {
				skip = true
			}
		}
		if !skip {
			dbs = append(dbs, name)
		}
	}
	sort.Strings(dbs)
	return dbs, nil
}
