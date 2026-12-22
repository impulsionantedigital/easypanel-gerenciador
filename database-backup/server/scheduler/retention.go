package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

// ApplyRetention deletes the target's oldest successful backups beyond its
// retention after job j (a finished backup) completed. j itself is never deleted.
func (s *Scheduler) ApplyRetention(ctx context.Context, j store.Job) error {
	if j.Kind != protocol.JobBackup || j.Status != store.StatusSuccess || j.TargetID == nil {
		return nil
	}
	// Only prune once the new backup is verified in S3.
	_, size, err := s.s3.Head(ctx, j.S3Key)
	switch {
	case err != nil:
		log.Printf("scheduler: retention skipped for job %d: head %s: %v", j.ID, j.S3Key, err)
		return nil
	case size <= 0 || size != j.SizeBytes || j.Sha256 == "":
		log.Printf("scheduler: retention skipped for job %d: unverified backup (size=%d reported=%d sha256 set=%t)",
			j.ID, size, j.SizeBytes, j.Sha256 != "")
		return nil
	}
	t, err := s.st.GetTarget(*j.TargetID)
	if err != nil {
		return fmt.Errorf("retention: %w", err)
	}
	keep := t.Retention
	if keep < 1 {
		keep = 1
	}
	jobs, err := s.st.SuccessfulBackups(t.ID) // newest first
	if err != nil {
		return fmt.Errorf("retention: %w", err)
	}
	if len(jobs) <= keep {
		return nil
	}
	for _, old := range jobs[keep:] {
		if old.ID == j.ID {
			continue
		}
		if err := s.s3.Delete(ctx, old.S3Key); err != nil && !errors.Is(err, s3store.ErrNotFound) {
			log.Printf("scheduler: retention: delete %s: %v", old.S3Key, err)
			continue
		}
		if err := s.st.MarkDeleted(old.ID, s.now()); err != nil {
			log.Printf("scheduler: retention: mark deleted job %d: %v", old.ID, err)
		}
	}
	return nil
}
