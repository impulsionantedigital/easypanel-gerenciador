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
	if err != nil && !errors.Is(err, s3store.ErrNotFound) {
		log.Printf("scheduler: retention skipped for job %d: head %s: %v", j.ID, j.S3Key, err) // transient
		return nil
	}
	reason := ""
	switch {
	case err != nil:
		reason = "objeto ausente"
	case size <= 0:
		reason = "objeto vazio"
	case size != j.SizeBytes:
		reason = fmt.Sprintf("tamanho divergente (S3=%d, reportado=%d)", size, j.SizeBytes)
	case j.Sha256 == "":
		reason = "sha256 ausente"
	}
	if reason != "" {
		log.Printf("scheduler: retention skipped for job %d: %s", j.ID, reason)
		if err := s.st.FailUnverified(j.ID, reason, s.now()); err != nil {
			log.Printf("scheduler: mark job %d unverified: %v", j.ID, err)
		}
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
	// Count only verified backups (sha256 and size known) toward keep; j is
	// always counted. Nothing is deleted unless keep such backups exist.
	cutoff := -1
	for n, i := 0, 0; i < len(jobs); i++ {
		if jobs[i].ID == j.ID || (jobs[i].Sha256 != "" && jobs[i].SizeBytes > 0) {
			if n++; n == keep {
				cutoff = i
				break
			}
		}
	}
	if cutoff < 0 {
		return nil
	}
	for _, old := range jobs[cutoff+1:] {
		if old.ID == j.ID {
			continue
		}
		if err := ctx.Err(); err != nil { // shutdown: stop before the next delete
			return err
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
