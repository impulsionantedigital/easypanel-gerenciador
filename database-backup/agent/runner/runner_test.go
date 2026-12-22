//go:build integration

package runner

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/dbclient"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/testenv"
)

// fakeClient is a dbclient.Client double that records calls.
type fakeClient struct {
	mu sync.Mutex

	dumpData   []byte
	dumpErr    error
	dumpStderr string
	dumpWait   bool // block until ctx is cancelled after writing
	dumpPanic  bool

	events       []string
	restored     []byte
	restoreErr   error
	restoreCheck func() // runs inside Restore (e.g. to inspect temp dir)
}

func (f *fakeClient) Version(ctx context.Context) (string, error) { return "99.1", nil }
func (f *fakeClient) ListDatabases(ctx context.Context) ([]string, error) {
	return nil, nil
}

func (f *fakeClient) Dump(ctx context.Context, db string, w io.Writer, stderr io.Writer) error {
	if _, err := w.Write(f.dumpData); err != nil {
		return err
	}
	if f.dumpStderr != "" {
		io.WriteString(stderr, f.dumpStderr)
	}
	if f.dumpPanic {
		panic("dump panic")
	}
	if f.dumpWait {
		<-ctx.Done()
		return ctx.Err()
	}
	return f.dumpErr
}

func (f *fakeClient) Recreate(ctx context.Context, db string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "recreate")
	return nil
}

func (f *fakeClient) Restore(ctx context.Context, db string, r io.Reader, stderr io.Writer) error {
	f.mu.Lock()
	f.events = append(f.events, "restore")
	f.mu.Unlock()
	if f.restoreCheck != nil {
		f.restoreCheck()
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.restored = b
	if f.restoreErr != nil {
		io.WriteString(stderr, "restore stderr")
	}
	return f.restoreErr
}

// incompressible returns n pseudo-random bytes (fixed seed) so gzip cannot shrink
// them and the upload crosses the 16 MiB multipart part size.
func incompressible(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(42)).Read(b)
	return b
}

func assertNoUpload(t *testing.T, r *Runner, key string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := r.Store.Head(ctx, key); !errors.Is(err, s3store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if ups, err := r.Store.ListMultipartUploads(ctx, key); err != nil || len(ups) != 0 {
		t.Fatalf("leaked multipart uploads: %v (err %v)", ups, err)
	}
}

func newStore(t *testing.T) *s3store.Store {
	t.Helper()
	s, err := s3store.New(context.Background(), s3store.Config{
		Bucket: "test", Region: "us-east-1", AccessKey: "minioadmin", SecretKey: "secret123",
		Endpoint: "http://" + testenv.MinIOEndpoint(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type logCollector struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logCollector) sink(_ context.Context, s string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.text.WriteString(s)
	return nil
}

func (l *logCollector) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func newRunner(t *testing.T, fc *fakeClient) (*Runner, string) {
	t.Helper()
	tmp := t.TempDir()
	return &Runner{Clients: map[string]dbclient.Client{"c1": fc}, Store: newStore(t), TempDir: tmp}, tmp
}

func uniqueKey(t *testing.T) string {
	return fmt.Sprintf("runner-test/%s-%d.sql.gz", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
}

func assertTempEmpty(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("temp dir not empty: %v", ents)
	}
}

func gz(t *testing.T, s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.Bytes()
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func TestBackupSuccess(t *testing.T) {
	ctx := context.Background()
	fc := &fakeClient{dumpData: []byte("SELECT 1;\n")}
	r, _ := newRunner(t, fc)
	key := uniqueKey(t)
	t.Cleanup(func() { r.Store.Delete(ctx, key) })
	lc := &logCollector{}

	fin := r.Run(ctx, protocol.Job{ID: 1, Kind: protocol.JobBackup, Connection: "c1", Database: "my-app", S3Key: key,
		Meta: map[string]string{"database": "my-app", "server": "s"}}, lc.sink)
	if fin.Status != protocol.StatusSuccess || fin.SizeBytes <= 0 || fin.Error != "" {
		t.Fatalf("finish: %+v", fin)
	}
	meta, size, err := r.Store.Head(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if size != fin.SizeBytes {
		t.Fatalf("size %d != %d", size, fin.SizeBytes)
	}
	if meta["db-version"] != "99.1" {
		t.Fatalf("meta missing db-version: %v", meta)
	}
	if meta["database"] != "my-app" {
		t.Fatalf("meta missing database: %v", meta)
	}
	rc, err := r.Store.Download(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	raw, _ := io.ReadAll(rc)
	if fin.Sha256 != sum(raw) {
		t.Fatalf("sha256 %s != %s", fin.Sha256, sum(raw))
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if string(plain) != "SELECT 1;\n" {
		t.Fatalf("plain %q", plain)
	}
	if lc.String() == "" {
		t.Fatal("expected progress log")
	}
}

func TestBackupDumpFailsMidway(t *testing.T) {
	ctx := context.Background()
	big := incompressible(20 << 20)
	fc := &fakeClient{dumpData: big, dumpErr: errors.New("boom"), dumpStderr: "access denied"}
	r, _ := newRunner(t, fc)
	key := uniqueKey(t)
	lc := &logCollector{}

	fin := r.Run(ctx, protocol.Job{ID: 2, Kind: protocol.JobBackup, Connection: "c1", Database: "d", S3Key: key}, lc.sink)
	if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "boom") || fin.Sha256 != "" {
		t.Fatalf("finish: %+v", fin)
	}
	if !strings.Contains(lc.String(), "access denied") {
		t.Fatalf("log: %q", lc.String())
	}
	assertNoUpload(t, r, key)
}

func TestBackupCancelled(t *testing.T) {
	fc := &fakeClient{dumpData: incompressible(20 << 20), dumpWait: true}
	r, _ := newRunner(t, fc)
	key := uniqueKey(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()

	fin := r.Run(ctx, protocol.Job{ID: 3, Kind: protocol.JobBackup, Connection: "c1", Database: "d", S3Key: key}, (&logCollector{}).sink)
	if fin.Status != protocol.StatusFailed {
		t.Fatalf("finish: %+v", fin)
	}
	assertNoUpload(t, r, key)
}

func TestBackupUploadFails(t *testing.T) {
	fc := &fakeClient{dumpData: incompressible(20 << 20)}
	r, _ := newRunner(t, fc)
	bad, err := s3store.New(context.Background(), s3store.Config{
		Bucket: "no-such-bucket", Region: "us-east-1", AccessKey: "minioadmin", SecretKey: "secret123",
		Endpoint: "http://" + testenv.MinIOEndpoint(),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Store = bad
	lc := &logCollector{}
	done := make(chan protocol.JobFinish, 1)
	go func() {
		done <- r.Run(context.Background(), protocol.Job{ID: 4, Kind: protocol.JobBackup, Connection: "c1", Database: "d", S3Key: "k.sql.gz"}, lc.sink)
	}()
	select {
	case fin := <-done:
		if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "upload") || strings.Contains(fin.Error, "dump falhou") {
			t.Fatalf("finish: %+v", fin)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run deadlocked after upload failure")
	}
}

func TestBackupDumpPanics(t *testing.T) {
	fc := &fakeClient{dumpData: []byte("x"), dumpPanic: true}
	r, _ := newRunner(t, fc)
	key := uniqueKey(t)
	fin := r.Run(context.Background(), protocol.Job{Kind: protocol.JobBackup, Connection: "c1", Database: "d", S3Key: key}, (&logCollector{}).sink)
	if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "pânico") {
		t.Fatalf("finish: %+v", fin)
	}
	assertNoUpload(t, r, key)
}

func TestRestoreNotGzipDoesNotRecreate(t *testing.T) {
	fc := &fakeClient{}
	r, tmp := newRunner(t, fc)
	key := uniqueKey(t)
	data := []byte("this is plain text, not gzip")
	putObject(t, r, key, data)
	fin := r.Run(context.Background(), protocol.Job{Kind: protocol.JobRestore, Connection: "c1", Database: "d",
		S3Key: key, Sha256: sum(data)}, (&logCollector{}).sink)
	if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "gzip") {
		t.Fatalf("finish: %+v", fin)
	}
	if len(fc.events) != 0 {
		t.Fatalf("Recreate must not be called: %v", fc.events)
	}
	assertTempEmpty(t, tmp)
}

func TestUnknownConnection(t *testing.T) {
	r, _ := newRunner(t, &fakeClient{})
	fin := r.Run(context.Background(), protocol.Job{Kind: protocol.JobBackup, Connection: "nope", S3Key: "x"}, (&logCollector{}).sink)
	if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "nope") {
		t.Fatalf("finish: %+v", fin)
	}
}

func putObject(t *testing.T, r *Runner, key string, data []byte) {
	t.Helper()
	if _, err := r.Store.Upload(context.Background(), key, bytes.NewReader(data), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Store.Delete(context.Background(), key) })
}

func TestRestoreMissingHash(t *testing.T) {
	fc := &fakeClient{}
	r, tmp := newRunner(t, fc)
	key := uniqueKey(t)
	putObject(t, r, key, gz(t, "x"))
	fin := r.Run(context.Background(), protocol.Job{Kind: protocol.JobRestore, Connection: "c1", Database: "d", S3Key: key}, (&logCollector{}).sink)
	if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "hash de integridade ausente") {
		t.Fatalf("finish: %+v", fin)
	}
	if len(fc.events) != 0 {
		t.Fatalf("client called: %v", fc.events)
	}
	assertTempEmpty(t, tmp)
}

func TestRestoreMissingObject(t *testing.T) {
	fc := &fakeClient{}
	r, tmp := newRunner(t, fc)
	fin := r.Run(context.Background(), protocol.Job{Kind: protocol.JobRestore, Connection: "c1", Database: "d",
		S3Key: uniqueKey(t), Sha256: sum([]byte("x"))}, (&logCollector{}).sink)
	if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "arquivo não encontrado no S3") {
		t.Fatalf("finish: %+v", fin)
	}
	if len(fc.events) != 0 {
		t.Fatalf("client called: %v", fc.events)
	}
	assertTempEmpty(t, tmp)
}

func TestRestoreSuccess(t *testing.T) {
	fc := &fakeClient{}
	r, tmp := newRunner(t, fc)
	key := uniqueKey(t)
	data := gz(t, "CREATE TABLE t(id int);\n")
	putObject(t, r, key, data)
	fc.restoreCheck = func() {
		ents, _ := os.ReadDir(tmp)
		if len(ents) != 1 || !strings.HasPrefix(ents[0].Name(), "dbbackup-restore-") || !strings.HasSuffix(ents[0].Name(), ".sql.gz") {
			t.Errorf("expected temp file during restore, got %v", ents)
		}
	}

	fin := r.Run(context.Background(), protocol.Job{Kind: protocol.JobRestore, Connection: "c1", Database: "d",
		S3Key: key, Sha256: sum(data)}, (&logCollector{}).sink)
	if fin.Status != protocol.StatusSuccess {
		t.Fatalf("finish: %+v", fin)
	}
	if strings.Join(fc.events, ",") != "recreate,restore" {
		t.Fatalf("events: %v", fc.events)
	}
	if string(fc.restored) != "CREATE TABLE t(id int);\n" {
		t.Fatalf("restored %q", fc.restored)
	}
	assertTempEmpty(t, tmp)
}

func TestRestoreHashMismatch(t *testing.T) {
	fc := &fakeClient{}
	r, tmp := newRunner(t, fc)
	key := uniqueKey(t)
	putObject(t, r, key, gz(t, "evil"))
	fin := r.Run(context.Background(), protocol.Job{Kind: protocol.JobRestore, Connection: "c1", Database: "d",
		S3Key: key, Sha256: sum([]byte("something else"))}, (&logCollector{}).sink)
	if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "hash não confere") {
		t.Fatalf("finish: %+v", fin)
	}
	if len(fc.events) != 0 {
		t.Fatalf("Recreate/Restore must not be called: %v", fc.events)
	}
	assertTempEmpty(t, tmp)
}

func TestRestoreFailureRemovesTempFile(t *testing.T) {
	fc := &fakeClient{restoreErr: errors.New("psql exploded")}
	r, tmp := newRunner(t, fc)
	key := uniqueKey(t)
	data := gz(t, "x")
	putObject(t, r, key, data)
	lc := &logCollector{}
	fin := r.Run(context.Background(), protocol.Job{Kind: protocol.JobRestore, Connection: "c1", Database: "d",
		S3Key: key, Sha256: sum(data)}, lc.sink)
	if fin.Status != protocol.StatusFailed || !strings.Contains(fin.Error, "psql exploded") {
		t.Fatalf("finish: %+v", fin)
	}
	if !strings.Contains(lc.String(), "restore stderr") {
		t.Fatalf("log: %q", lc.String())
	}
	assertTempEmpty(t, tmp)
}
