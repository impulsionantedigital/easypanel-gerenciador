//go:build integration

package s3store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/testenv"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(context.Background(), Config{
		Bucket: "test", Region: "us-east-1", AccessKey: "minioadmin", SecretKey: "secret123",
		Endpoint: "http://" + testenv.MinIOEndpoint(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func randBytes(t *testing.T, n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestUploadDownloadMeta(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	key := "it/meta-" + time.Now().Format("150405.000")
	data := randBytes(t, 20<<20)
	n, err := s.Upload(ctx, key, bytes.NewReader(data), map[string]string{"database": "app"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Delete(ctx, key) })
	if n != int64(len(data)) {
		t.Errorf("uploaded %d want %d", n, len(data))
	}
	meta, size, err := s.Head(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if meta["database"] != "app" || size != int64(len(data)) {
		t.Errorf("head meta=%v size=%d", meta, size)
	}
	rc, err := s.Download(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if !bytes.Equal(got, data) {
		t.Error("downloaded bytes differ")
	}
}

type failingReader struct {
	left int
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.left <= 0 {
		return 0, errors.New("boom")
	}
	if len(p) > f.left {
		p = p[:f.left]
	}
	n, _ := rand.Read(p)
	f.left -= n
	return n, nil
}

func TestUploadAbortOnReaderError(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	key := "it/abort-" + time.Now().Format("150405.000")
	if _, err := s.Upload(ctx, key, &failingReader{left: 17 << 20}, nil); err == nil {
		t.Fatal("expected error")
	}
	if _, _, err := s.Head(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Head err = %v, want ErrNotFound", err)
	}
	if ups, err := s.ListMultipartUploads(ctx, key); err != nil || len(ups) != 0 {
		t.Fatalf("leaked multipart uploads: %v (err %v)", ups, err)
	}
}

func TestUploadAbortOnContextCancel(t *testing.T) {
	s := newTestStore(t)
	key := "it/abort-ctx-" + time.Now().Format("150405.000")
	ctx, cancel := context.WithCancel(context.Background())
	pr, pw := io.Pipe()
	go func() {
		pw.Write(randBytes(t, 17<<20))
		time.Sleep(200 * time.Millisecond)
		cancel()
		pw.CloseWithError(errors.New("cancelled"))
	}()
	if _, err := s.Upload(ctx, key, pr, nil); err == nil {
		t.Fatal("expected error")
	}
	bg := context.Background()
	if _, _, err := s.Head(bg, key); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Head err = %v, want ErrNotFound", err)
	}
	if ups, err := s.ListMultipartUploads(bg, key); err != nil || len(ups) != 0 {
		t.Fatalf("leaked multipart uploads: %v (err %v)", ups, err)
	}
}

func TestPresignGet(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	key := "it/presign-" + time.Now().Format("150405.000")
	if _, err := s.Upload(ctx, key, bytes.NewReader([]byte("hello")), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Delete(ctx, key) })
	u, err := s.PresignGet(ctx, key, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(b) != "hello" {
		t.Errorf("status %d body %q", resp.StatusCode, b)
	}
}

func TestListPrefix(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	pfx := "it/list-" + time.Now().Format("150405.000") + "/"
	const n = 1005 // more than one ListObjectsV2 page
	for i := 0; i < n; i++ {
		key := pfx + string(rune('a'+i%26)) + "-" + time.Duration(i).String()
		if _, err := s.Upload(ctx, key, bytes.NewReader([]byte("x")), nil); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Delete(ctx, key) })
	}
	if _, err := s.Upload(ctx, "it/other-"+pfx, bytes.NewReader([]byte("x")), nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Delete(ctx, "it/other-"+pfx) })
	objs, err := s.ListPrefix(ctx, pfx)
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != n {
		t.Fatalf("got %d objects want %d", len(objs), n)
	}
	if objs[0].LastModified.IsZero() {
		t.Error("LastModified not set")
	}
}
