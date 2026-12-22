//go:build integration

package scheduler

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/testenv"
)

func TestSelfBackup(t *testing.T) {
	ctx := context.Background()
	s3, err := s3store.New(ctx, s3store.Config{
		Bucket: "test", Region: "us-east-1", AccessKey: "minioadmin", SecretKey: "secret123",
		Endpoint: "http://" + testenv.MinIOEndpoint(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// clean slate under _central/
	old, err := s3.ListPrefix(ctx, "_central/")
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range old {
		s3.Delete(ctx, o.Key)
	}
	t.Cleanup(func() {
		objs, _ := s3.ListPrefix(ctx, "_central/")
		for _, o := range objs {
			s3.Delete(ctx, o.Key)
		}
	})
	for _, k := range []string{"2026-12-18", "2026-12-19", "2026-12-20"} {
		if _, err := s3.Upload(ctx, "_central/"+k+".db.gz", bytes.NewReader([]byte("old")), nil); err != nil {
			t.Fatal(err)
		}
	}

	e := newEnv(t)
	e.sch.s3 = s3
	tmpBefore, _ := filepath.Glob(filepath.Join(os.TempDir(), "selfbackup-*"))
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) // 09:00 in Sao Paulo, same day
	if err := e.sch.SelfBackup(ctx, now); err != nil {
		t.Fatal(err)
	}

	rc, err := s3.Download(ctx, "_central/2026-12-22.db.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	zr, err := gzip.NewReader(rc)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "restored.db")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tbl := range []string{"agents", "targets", "jobs"} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&n); err != nil {
			t.Errorf("table %s: %v", tbl, err)
		}
	}
	var name string
	if err := db.QueryRow("SELECT name FROM agents").Scan(&name); err != nil || name != "srv" {
		t.Errorf("agent row: %q %v", name, err)
	}

	left, err := s3.ListPrefix(ctx, "_central/")
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 2 || left[0].Key != "_central/2026-12-20.db.gz" || left[1].Key != "_central/2026-12-22.db.gz" {
		t.Errorf("left=%v", left)
	}
	tmpAfter, _ := filepath.Glob(filepath.Join(os.TempDir(), "selfbackup-*"))
	if len(tmpAfter) != len(tmpBefore) {
		t.Errorf("temp files leaked: %v", tmpAfter)
	}
}
