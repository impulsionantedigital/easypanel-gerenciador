package testenv

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
)

// PostgresDSN creates an empty database for the test on the server of
// TEST_DATABASE_URL (a postgres:// URL of a user allowed to CREATE DATABASE)
// and returns its URL; the database is dropped at cleanup. The test is
// skipped when TEST_DATABASE_URL is unset (make test sets it).
func PostgresDSN(t testing.TB) string {
	t.Helper()
	base := Get("TEST_DATABASE_URL", "")
	if base == "" {
		t.Skip("TEST_DATABASE_URL não definida: rode com make test (sobe um Postgres de teste)")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatalf("TEST_DATABASE_URL deve ser uma URL postgres://: %q", base)
	}
	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	name := "test_" + hex.EncodeToString(b[:])
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
		admin.Close()
		t.Fatalf("criar banco de teste: %v", err)
	}
	t.Cleanup(func() {
		defer admin.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`); err != nil {
			t.Errorf("apagar banco de teste %s: %v", name, err)
		}
	})
	u.Path = "/" + name
	return u.String()
}
