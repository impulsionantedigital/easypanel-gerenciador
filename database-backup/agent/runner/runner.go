package runner

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/dbclient"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
)

// logEvery is how often the log buffer reports to the central (the protocol
// requires a sign of life at least every 60s).
const logEvery = 30 * time.Second

type Runner struct {
	Clients map[string]dbclient.Client
	Store   *s3store.Store
	// TempDir holds the temporary restore file; defaults to os.TempDir().
	TempDir string
}

// Run executes a backup or restore job and reports the outcome. It never
// panics; it closes the log buffer before returning.
func (r *Runner) Run(ctx context.Context, job protocol.Job, log LogSink) (fin protocol.JobFinish) {
	lb := NewLogBuffer(log, logEvery)
	defer lb.Close()
	defer func() {
		if p := recover(); p != nil {
			fmt.Fprintf(lb, "erro interno: %v\n", p)
			fin = protocol.JobFinish{Status: protocol.StatusFailed, Error: fmt.Sprintf("erro interno: %v", p)}
		}
	}()

	client, ok := r.Clients[job.Connection]
	if !ok {
		return failed(lb, fmt.Errorf("conexão desconhecida: %q", job.Connection))
	}
	switch job.Kind {
	case protocol.JobBackup:
		return r.backup(ctx, client, job, lb)
	case protocol.JobRestore:
		return r.restore(ctx, client, job, lb)
	default:
		return failed(lb, fmt.Errorf("tipo de job desconhecido: %q", job.Kind))
	}
}

func failed(lb io.Writer, err error) protocol.JobFinish {
	fmt.Fprintf(lb, "Falha: %v\n", err)
	return protocol.JobFinish{Status: protocol.StatusFailed, Error: err.Error()}
}

func (r *Runner) backup(ctx context.Context, client dbclient.Client, job protocol.Job, lb *LogBuffer) protocol.JobFinish {
	ver, err := client.Version(ctx)
	if err != nil {
		return failed(lb, fmt.Errorf("obter versão do banco: %w", err))
	}
	meta := make(map[string]string, len(job.Meta)+1)
	for k, v := range job.Meta {
		meta[k] = v
	}
	meta["db-version"] = ver

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	fmt.Fprintf(lb, "Iniciando backup de %q...\n", job.Database)
	pr, pw := io.Pipe()
	h := sha256.New()
	zw := gzip.NewWriter(io.MultiWriter(pw, h))

	type dumpResult struct {
		err     error
		genuine bool // dump failed on its own, not as a consequence of a failed upload
	}
	var uploadFailed atomic.Bool
	dumpDone := make(chan dumpResult, 1)
	go func() {
		var err error
		func() {
			defer func() {
				if p := recover(); p != nil {
					err = fmt.Errorf("pânico no dump: %v", p)
				}
			}()
			err = client.Dump(ctx, job.Database, zw, lb)
			if err == nil {
				err = zw.Close()
			}
		}()
		res := dumpResult{err: err, genuine: err != nil && !uploadFailed.Load()}
		if err != nil {
			pw.CloseWithError(err) // makes the upload abort
		} else {
			pw.Close()
		}
		dumpDone <- res
	}()

	size, upErr := r.Store.Upload(ctx, job.S3Key, pr, meta)
	if upErr != nil {
		uploadFailed.Store(true)
		cancel()
		pr.CloseWithError(upErr) // unblock a dump stuck writing
	}
	dump := <-dumpDone
	if upErr != nil && dump.err != nil {
		fmt.Fprintf(lb, "Erro no dump: %v\n", dump.err)
		fmt.Fprintf(lb, "Erro no upload: %v\n", upErr)
	}
	switch {
	case dump.genuine:
		return failed(lb, fmt.Errorf("dump falhou: %w", dump.err))
	case upErr != nil:
		return failed(lb, fmt.Errorf("upload para o S3 falhou: %w", upErr))
	case dump.err != nil:
		return failed(lb, fmt.Errorf("dump falhou: %w", dump.err))
	case ctx.Err() != nil:
		return failed(lb, ctx.Err())
	}
	sum := hex.EncodeToString(h.Sum(nil))
	fmt.Fprintf(lb, "Backup concluído: %d bytes enviados.\n", size)
	return protocol.JobFinish{Status: protocol.StatusSuccess, SizeBytes: size, Sha256: sum}
}

func (r *Runner) restore(ctx context.Context, client dbclient.Client, job protocol.Job, lb *LogBuffer) protocol.JobFinish {
	if job.Sha256 == "" {
		return failed(lb, errors.New("hash de integridade ausente"))
	}
	fmt.Fprintf(lb, "Verificando arquivo no S3...\n")
	if _, _, err := r.Store.Head(ctx, job.S3Key); err != nil {
		if errors.Is(err, s3store.ErrNotFound) {
			return failed(lb, errors.New("arquivo não encontrado no S3"))
		}
		return failed(lb, fmt.Errorf("consultar arquivo no S3: %w", err))
	}

	dir := r.TempDir
	if dir == "" {
		dir = os.TempDir()
	}
	f, err := os.CreateTemp(dir, "dbbackup-restore-*.sql.gz")
	if err != nil {
		return failed(lb, fmt.Errorf("criar arquivo temporário: %w", err))
	}
	defer os.Remove(f.Name())
	defer f.Close()

	fmt.Fprintf(lb, "Baixando backup...\n")
	got, err := download(ctx, r.Store, job.S3Key, f)
	if err != nil {
		return failed(lb, fmt.Errorf("download do S3 falhou: %w", err))
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(strings.TrimSpace(job.Sha256)))) != 1 {
		return failed(lb, errors.New("hash não confere: arquivo alterado ou corrompido; restauração abortada"))
	}
	fmt.Fprintf(lb, "Integridade verificada.\n")

	// Validate the gzip header before the destructive step.
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return failed(lb, fmt.Errorf("reabrir arquivo temporário: %w", err))
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return failed(lb, fmt.Errorf("arquivo gzip inválido: %w", err))
	}
	defer zr.Close()

	fmt.Fprintf(lb, "Recriando o banco %q...\n", job.Database)
	if err := client.Recreate(ctx, job.Database); err != nil {
		return failed(lb, fmt.Errorf("recriar banco falhou: %w", err))
	}
	fmt.Fprintf(lb, "Restaurando dados...\n")
	if err := client.Restore(ctx, job.Database, zr, lb); err != nil {
		return failed(lb, fmt.Errorf("restore falhou: %w", err))
	}
	fmt.Fprintf(lb, "Restauração concluída.\n")
	return protocol.JobFinish{Status: protocol.StatusSuccess}
}

// download copies the object into w and returns the hex SHA-256 of the bytes.
func download(ctx context.Context, s *s3store.Store, key string, w io.Writer) (string, error) {
	rc, err := s.Download(ctx, key)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(w, h), rc); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
