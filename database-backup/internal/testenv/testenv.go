// Package testenv resolves integration-test service addresses from env, defaulting to compose service names.
package testenv

import "os"

// Get returns the env var key or def when unset/empty.
func Get(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func MinIOEndpoint() string { return Get("TEST_MINIO_ENDPOINT", "minio:9000") }
func PG14() string          { return Get("TEST_PG14", "postgres14:5432") }
func PG17() string          { return Get("TEST_PG17", "postgres17:5432") }
func PG18() string          { return Get("TEST_PG18", "postgres18:5432") }
func MySQL8() string        { return Get("TEST_MYSQL8", "mysql8:3306") }
func MariaDB() string       { return Get("TEST_MARIADB", "mariadb:3306") }
