package s3store

import (
	"testing"
	"time"
)

func TestKeys(t *testing.T) {
	ts := time.Date(2026, 12, 22, 3, 4, 5, 0, time.UTC)
	cases := []struct{ tpl, srv, conn, db, want string }{
		{"", "srv1", "pg", "app", "srv1/pg/app/2026-12-22_03-04-05.sql.gz"},
		{"clientes/{banco}", "s", "c", "loja", "clientes/loja/loja/2026-12-22_03-04-05.sql.gz"},
		{"/a//b/", "s", "c", "d", "a/b/d/2026-12-22_03-04-05.sql.gz"},
	}
	for _, c := range cases {
		if got := BuildBackupKey(c.tpl, c.srv, c.conn, c.db, ts); got != c.want {
			t.Errorf("tpl %q: got %q want %q", c.tpl, got, c.want)
		}
	}
	if got := SelfBackupKey(ts); got != "_central/2026-12-22.db.gz" {
		t.Errorf("self key %q", got)
	}
}
