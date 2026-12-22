package s3store

import (
	"regexp"
	"testing"
	"time"
)

func TestKeys(t *testing.T) {
	ts := time.Date(2026, 12, 22, 3, 4, 5, 0, time.UTC)
	cases := []struct{ tpl, srv, conn, db, want string }{
		{"", "srv1", "pg", "app", "srv1/pg/app/2026-12-22_03-04-05-abc123.sql.gz"},
		{"clientes/{banco}", "s", "c", "loja", "clientes/loja/loja/2026-12-22_03-04-05-abc123.sql.gz"},
		{"/a//b/", "s", "c", "d", "a/b/d/2026-12-22_03-04-05-abc123.sql.gz"},
		{"", "s/x", "..", "a\\b", "s_x/_/a_b/2026-12-22_03-04-05-abc123.sql.gz"},
		{"", "s", "c", ".", "s/c/_/2026-12-22_03-04-05-abc123.sql.gz"},
		{"{servidor}/{conexao}", "_central", "c", "d", "__central/c/d/2026-12-22_03-04-05-abc123.sql.gz"},
		{"_central/x", "s", "c", "d", "__central/x/d/2026-12-22_03-04-05-abc123.sql.gz"},
		{"a/../b", "s", "c", "d", "a/_/b/d/2026-12-22_03-04-05-abc123.sql.gz"},
	}
	for _, c := range cases {
		if got := BuildBackupKeyWithSuffix(c.tpl, c.srv, c.conn, c.db, ts, "abc123"); got != c.want {
			t.Errorf("tpl %q: got %q want %q", c.tpl, got, c.want)
		}
	}
	if got := SelfBackupKey(ts); got != "_central/2026-12-22.db.gz" {
		t.Errorf("self key %q", got)
	}
}

func TestBuildBackupKeyRandomSuffix(t *testing.T) {
	ts := time.Date(2026, 12, 22, 3, 4, 5, 0, time.UTC)
	re := regexp.MustCompile(`^s/c/d/2026-12-22_03-04-05-[0-9a-f]{6}\.sql\.gz$`)
	a, b := BuildBackupKey("", "s", "c", "d", ts), BuildBackupKey("", "s", "c", "d", ts)
	if !re.MatchString(a) || !re.MatchString(b) {
		t.Fatalf("keys %q %q", a, b)
	}
	if a == b {
		t.Error("suffix not random")
	}
}
