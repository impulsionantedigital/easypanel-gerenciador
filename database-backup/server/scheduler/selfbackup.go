package scheduler

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
)

const selfBackupPrefix = "_central/"

var selfKeyRe = regexp.MustCompile(`^_central/\d{4}-\d{2}-\d{2}\.db\.gz$`)

// SelfBackup uploads a gzipped consistent copy of the SQLite database and
// prunes old copies beyond SelfBackupRetention.
func (s *Scheduler) SelfBackup(ctx context.Context, now time.Time) error {
	dir, err := os.MkdirTemp("", "selfbackup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	dbCopy := filepath.Join(dir, "central.db")
	if err := s.st.BackupTo(dbCopy); err != nil {
		return fmt.Errorf("self-backup: vacuum: %w", err)
	}
	gzPath := filepath.Join(dir, "central.db.gz")
	if err := gzipFile(dbCopy, gzPath); err != nil {
		return fmt.Errorf("self-backup: gzip: %w", err)
	}
	f, err := os.Open(gzPath)
	if err != nil {
		return err
	}
	defer f.Close()
	local := now.In(s.loc)
	key := s3store.SelfBackupKey(local)
	if _, err := s.s3.Upload(ctx, key, f, map[string]string{
		"created-at": local.Format(time.RFC3339),
	}); err != nil {
		return fmt.Errorf("self-backup: upload: %w", err)
	}
	return s.pruneSelfBackups(ctx, key)
}

func (s *Scheduler) pruneSelfBackups(ctx context.Context, fresh string) error {
	objs, err := s.s3.ListPrefix(ctx, selfBackupPrefix)
	if err != nil {
		return fmt.Errorf("self-backup: list: %w", err)
	}
	// only well-formed self-backup keys are candidates, never the fresh one
	cand := objs[:0:0]
	for _, o := range objs {
		if selfKeyRe.MatchString(o.Key) && o.Key != fresh {
			cand = append(cand, o)
		}
	}
	objs = cand
	keep := s.cfg.SelfBackupRetention
	if keep < 1 {
		keep = 1
	}
	// keys embed the date, so key order is chronological
	sort.Slice(objs, func(i, j int) bool { return objs[i].Key > objs[j].Key })
	keep-- // the fresh backup occupies one slot
	if len(objs) <= keep {
		return nil
	}
	var firstErr error
	for _, o := range objs[keep:] {
		if err := s.s3.Delete(ctx, o.Key); err != nil {
			log.Printf("scheduler: self-backup: delete %s: %v", o.Key, err)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func gzipFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	if _, err := io.Copy(zw, in); err != nil {
		out.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
