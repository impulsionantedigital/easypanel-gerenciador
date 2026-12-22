// Package dbclient wraps the database CLI tools (pg_dump/psql, mysqldump/mysql)
// used by the agent to dump and restore databases.
package dbclient

import (
	"context"
	"fmt"
	"io"
	"os"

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
