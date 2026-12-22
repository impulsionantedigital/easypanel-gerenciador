package loop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/client"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/config"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/dbclient"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/agent/runner"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

type fakeDB struct {
	dbclient.Client
	ver string
	dbs []string
	err error
}

func (f fakeDB) Version(context.Context) (string, error) { return f.ver, f.err }
func (f fakeDB) ListDatabases(context.Context) ([]string, error) {
	return f.dbs, f.err
}

func mk(url, tok string) *client.Client {
	c, err := client.New(url, tok, false)
	if err != nil {
		panic(err)
	}
	return c
}

type server struct {
	t      *testing.T
	mu     sync.Mutex
	jobs   []protocol.Job
	events []string // "start:ID" / "finish:ID"
	bodies map[string]string
	auth   []string
	fins   map[int64]protocol.JobFinish
	nfin   map[int64]int
	// startCodes are consumed per Start request (default 204).
	startCodes []int
	startCalls int
	active     int
	maxAct     int
}

func newServer(t *testing.T, jobs ...protocol.Job) (*server, *httptest.Server) {
	s := &server{t: t, jobs: jobs, bodies: map[string]string{}, fins: map[int64]protocol.JobFinish{}, nfin: map[int64]int{}}
	return s, httptest.NewServer(s)
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.auth = append(s.auth, r.Header.Get("Authorization"))
	b, _ := io.ReadAll(r.Body)
	p := r.URL.Path
	switch {
	case p == "/api/agent/jobs/next":
		if len(s.jobs) == 0 {
			w.WriteHeader(204)
			return
		}
		j := s.jobs[0]
		s.jobs = s.jobs[1:]
		json.NewEncoder(w).Encode(j)
		return
	case p == "/api/agent/heartbeat":
		s.bodies["heartbeat"] = string(b)
	case strings.HasSuffix(p, "/start"):
		s.startCalls++
		if len(s.startCodes) > 0 {
			code := s.startCodes[0]
			s.startCodes = s.startCodes[1:]
			if code != 204 {
				w.WriteHeader(code)
				return
			}
		}
		s.events = append(s.events, "start:"+strings.Split(p, "/")[4])
		s.active++
		if s.active > s.maxAct {
			s.maxAct = s.active
		}
	case strings.HasSuffix(p, "/finish"):
		id := strings.Split(p, "/")[4]
		s.events = append(s.events, "finish:"+id)
		s.active--
		var f protocol.JobFinish
		json.Unmarshal(b, &f)
		var n int64
		for _, c := range id {
			n = n*10 + int64(c-'0')
		}
		s.fins[n] = f
		s.nfin[n]++
	}
	w.WriteHeader(204)
}

func (s *server) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

type fakeRunner struct {
	hold    time.Duration
	started chan int64
	block   chan struct{} // if set, Run waits for ctx.Done
	success bool          // with block: return success (with Sha256) after ctx.Done
	calls   atomic.Int32
}

func (f *fakeRunner) Run(ctx context.Context, j protocol.Job, _ runner.LogSink) protocol.JobFinish {
	f.calls.Add(1)
	if f.started != nil {
		f.started <- j.ID
	}
	if f.block != nil {
		<-ctx.Done()
		if f.success {
			return protocol.JobFinish{Status: protocol.StatusSuccess, SizeBytes: 7, Sha256: "abc123"}
		}
		return protocol.JobFinish{Status: protocol.StatusFailed, Error: "x"}
	}
	time.Sleep(f.hold)
	return protocol.JobFinish{Status: protocol.StatusSuccess, SizeBytes: 1}
}

func fast(cfg config.Config, c *client.Client, r JobRunner, cl map[string]dbclient.Client) *Loop {
	return &Loop{Cfg: cfg, Client: c, Runner: r, Clients: cl,
		HeartbeatEvery: time.Hour, BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
		UnauthorizedWait: 20 * time.Millisecond, IdlePause: 5 * time.Millisecond,
		StartRetryWait: time.Millisecond, FinishTimeout: time.Second, FinishRetryWait: time.Millisecond}
}

func runLoop(t *testing.T, l *Loop) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	return func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return")
		}
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestHeartbeatHasNoSecrets(t *testing.T) {
	s, srv := newServer(t)
	defer srv.Close()
	cfg := config.Config{MaxConcurrent: 1, Conns: []config.DBConn{
		{Name: "pg", Type: protocol.DBPostgres, Password: "s3cr3t-pw", Databases: []string{"*"}},
		{Name: "my", Type: protocol.DBMySQL, Password: "other-pw", Databases: []string{"b", "ghost", "a"}},
		{Name: "bad", Type: protocol.DBMySQL, Password: "leak-pw", Databases: []string{"*"}},
	}}
	cl := map[string]dbclient.Client{
		"pg":  fakeDB{ver: "17.2", dbs: []string{"app", "Loja"}},
		"my":  fakeDB{ver: "8.0", dbs: []string{"a", "b", "c"}},
		"bad": fakeDB{err: errors.New("access denied using password leak-pw")},
	}
	stop := runLoop(t, fast(cfg, mk(srv.URL, "tok"), &fakeRunner{}, cl))
	waitFor(t, "heartbeat", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.bodies["heartbeat"] != "" })
	stop()
	body := s.bodies["heartbeat"]
	for _, pw := range []string{"s3cr3t-pw", "other-pw", "leak-pw"} {
		if strings.Contains(body, pw) {
			t.Fatalf("secret %q in heartbeat: %s", pw, body)
		}
	}
	var hb protocol.Heartbeat
	if err := json.Unmarshal([]byte(body), &hb); err != nil {
		t.Fatal(err)
	}
	if hb.AgentVersion != Version || len(hb.Connections) != 3 {
		t.Fatalf("%+v", hb)
	}
	if got := strings.Join(hb.Connections[0].Databases, ","); got != "app,Loja" || hb.Connections[0].ServerVersion != "17.2" {
		t.Fatalf("pg: %+v", hb.Connections[0])
	}
	if got := strings.Join(hb.Connections[1].Databases, ","); got != "b,a" {
		t.Fatalf("filter/order: %q", got)
	}
	if hb.Connections[2].Error == "" || !strings.Contains(body, `"databases":[]`) {
		t.Fatalf("bad conn: %s", body)
	}
}

func TestOneJobPerConnection(t *testing.T) {
	s, srv := newServer(t,
		protocol.Job{ID: 1, Kind: protocol.JobBackup, Connection: "a"},
		protocol.Job{ID: 2, Kind: protocol.JobBackup, Connection: "a"})
	defer srv.Close()
	cfg := config.Config{MaxConcurrent: 2}
	stop := runLoop(t, fast(cfg, mk(srv.URL, "t"), &fakeRunner{hold: 100 * time.Millisecond}, nil))
	waitFor(t, "4 events", func() bool { return len(s.snapshot()) >= 4 })
	stop()
	want := "start:1,finish:1,start:2,finish:2"
	if got := strings.Join(s.snapshot(), ","); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	s, srv := newServer(t,
		protocol.Job{ID: 1, Connection: "a"}, protocol.Job{ID: 2, Connection: "b"}, protocol.Job{ID: 3, Connection: "c"})
	defer srv.Close()
	cfg := config.Config{MaxConcurrent: 2}
	stop := runLoop(t, fast(cfg, mk(srv.URL, "t"), &fakeRunner{hold: 100 * time.Millisecond}, nil))
	waitFor(t, "all finished", func() bool { return len(s.snapshot()) >= 6 })
	stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.maxAct != 2 {
		t.Fatalf("max concurrent = %d, want 2", s.maxAct)
	}
}

func TestAuthHeader(t *testing.T) {
	s, srv := newServer(t, protocol.Job{ID: 1, Connection: "a"})
	defer srv.Close()
	cfg := config.Config{MaxConcurrent: 1}
	stop := runLoop(t, fast(cfg, mk(srv.URL, "tok"), &fakeRunner{}, nil))
	waitFor(t, "finish", func() bool { return len(s.snapshot()) >= 2 })
	stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.auth) < 3 {
		t.Fatalf("few requests: %d", len(s.auth))
	}
	for _, a := range s.auth {
		if a != "Bearer tok" {
			t.Fatalf("auth = %q", a)
		}
	}
}

func TestShutdownFinishesRunningJobAsFailed(t *testing.T) {
	s, srv := newServer(t, protocol.Job{ID: 9, Connection: "a"})
	defer srv.Close()
	fr := &fakeRunner{block: make(chan struct{}), started: make(chan int64, 1)}
	stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, mk(srv.URL, "t"), fr, nil))
	<-fr.started
	stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.nfin[9] != 1 {
		t.Fatalf("finish count = %d, want 1", s.nfin[9])
	}
	f, ok := s.fins[9]
	if !ok || f.Status != protocol.StatusFailed || f.Error != "agente encerrado" {
		t.Fatalf("finish = %+v ok=%v", f, ok)
	}
}

func TestRecoversFromErrorsAndUnauthorized(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/jobs/next" {
			w.WriteHeader(204)
			return
		}
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		switch n {
		case 1:
			w.WriteHeader(500)
		case 2:
			w.WriteHeader(401)
		default:
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, mk(srv.URL, "t"), &fakeRunner{}, nil))
	waitFor(t, "polling continues", func() bool { mu.Lock(); defer mu.Unlock(); return calls >= 4 })
	stop()
}

func (s *server) finCount(id int64) int { s.mu.Lock(); defer s.mu.Unlock(); return s.nfin[id] }

func TestShutdownKeepsSuccessfulResult(t *testing.T) {
	s, srv := newServer(t, protocol.Job{ID: 4, Connection: "a"})
	defer srv.Close()
	fr := &fakeRunner{block: make(chan struct{}), started: make(chan int64, 1), success: true}
	stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, mk(srv.URL, "t"), fr, nil))
	<-fr.started
	stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.fins[4]
	if s.nfin[4] != 1 || f.Status != protocol.StatusSuccess || f.Sha256 != "abc123" || f.SizeBytes != 7 {
		t.Fatalf("finish = %+v n=%d", f, s.nfin[4])
	}
}

func TestQueuedJobsFailedAtShutdownAndDoNotUseSlot(t *testing.T) {
	s, srv := newServer(t,
		protocol.Job{ID: 1, Connection: "a"}, protocol.Job{ID: 2, Connection: "a"}, protocol.Job{ID: 3, Connection: "b"})
	defer srv.Close()
	fr := &fakeRunner{block: make(chan struct{}), started: make(chan int64, 10)}
	l := fast(config.Config{MaxConcurrent: 2}, mk(srv.URL, "t"), fr, nil)
	stop := runLoop(t, l)
	// job 3 (other connection) must start although job 2 is queued behind job 1.
	got := map[int64]bool{}
	for i := 0; i < 2; i++ {
		select {
		case id := <-fr.started:
			got[id] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("only started %v", got)
		}
	}
	if !got[1] || !got[3] {
		t.Fatalf("started %v, want 1 and 3", got)
	}
	waitFor(t, "job 2 queued", func() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.queued == 1 })
	stop()
	for _, id := range []int64{1, 2, 3} {
		if n := s.finCount(id); n != 1 {
			t.Fatalf("job %d finish count = %d", id, n)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.fins[2]; f.Status != protocol.StatusFailed || f.Error != "agente encerrado" {
		t.Fatalf("queued job finish = %+v", f)
	}
	if fr.calls.Load() != 2 {
		t.Fatalf("queued job ran: calls=%d", fr.calls.Load())
	}
}

func TestAllowlist(t *testing.T) {
	cfg := config.Config{MaxConcurrent: 1, Conns: []config.DBConn{
		{Name: "my", Type: protocol.DBMySQL, Databases: []string{"*"}},
		{Name: "pg", Type: protocol.DBPostgres, Databases: []string{"app"}},
	}}
	jobs := []protocol.Job{
		{ID: 1, Kind: protocol.JobBackup, Connection: "my", Database: "mysql"},
		{ID: 2, Kind: protocol.JobRestore, Connection: "pg", Database: "postgres"},
		{ID: 3, Kind: protocol.JobBackup, Connection: "pg", Database: "other"},
		{ID: 4, Kind: protocol.JobBackup, Connection: "pg", Database: "app"},
		{ID: 5, Kind: protocol.JobBackup, Connection: "my", Database: "anything"},
		{ID: 6, Kind: protocol.JobBackup, Connection: "unknown", Database: "x"},
	}
	s, srv := newServer(t, jobs...)
	defer srv.Close()
	fr := &fakeRunner{}
	stop := runLoop(t, fast(cfg, mk(srv.URL, "t"), fr, nil))
	waitFor(t, "6 finishes", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.fins) == 6
	})
	stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range []int64{1, 2, 3} {
		if f := s.fins[id]; f.Status != protocol.StatusFailed || !strings.Contains(f.Error, "banco não permitido") {
			t.Fatalf("job %d: %+v", id, f)
		}
	}
	for _, id := range []int64{4, 5, 6} {
		if s.fins[id].Status != protocol.StatusSuccess {
			t.Fatalf("job %d should have run: %+v", id, s.fins[id])
		}
	}
	if fr.calls.Load() != 3 {
		t.Fatalf("runner calls = %d, want 3", fr.calls.Load())
	}
}

func TestStartGate(t *testing.T) {
	t.Run("409 skips job", func(t *testing.T) {
		s, srv := newServer(t, protocol.Job{ID: 1, Connection: "a"})
		s.startCodes = []int{409}
		defer srv.Close()
		fr := &fakeRunner{}
		stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, mk(srv.URL, "t"), fr, nil))
		waitFor(t, "start call", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.startCalls >= 1 })
		time.Sleep(100 * time.Millisecond)
		stop()
		s.mu.Lock()
		defer s.mu.Unlock()
		if fr.calls.Load() != 0 || s.startCalls != 1 || len(s.nfin) != 0 {
			t.Fatalf("calls=%d starts=%d fins=%v", fr.calls.Load(), s.startCalls, s.nfin)
		}
	})
	t.Run("401 skips job", func(t *testing.T) {
		s, srv := newServer(t, protocol.Job{ID: 1, Connection: "a"})
		s.startCodes = []int{401}
		defer srv.Close()
		fr := &fakeRunner{}
		stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, mk(srv.URL, "t"), fr, nil))
		waitFor(t, "start call", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.startCalls >= 1 })
		time.Sleep(100 * time.Millisecond)
		stop()
		if fr.calls.Load() != 0 {
			t.Fatal("job ran after 401")
		}
	})
	t.Run("500,500,204 runs", func(t *testing.T) {
		s, srv := newServer(t, protocol.Job{ID: 1, Connection: "a"})
		s.startCodes = []int{500, 500, 204}
		defer srv.Close()
		fr := &fakeRunner{}
		stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, mk(srv.URL, "t"), fr, nil))
		waitFor(t, "finish", func() bool { return s.finCount(1) == 1 })
		stop()
		if fr.calls.Load() != 1 {
			t.Fatalf("calls = %d", fr.calls.Load())
		}
	})
	t.Run("500 x3 skips", func(t *testing.T) {
		s, srv := newServer(t, protocol.Job{ID: 1, Connection: "a"})
		s.startCodes = []int{500, 500, 500}
		defer srv.Close()
		fr := &fakeRunner{}
		stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, mk(srv.URL, "t"), fr, nil))
		waitFor(t, "3 start calls", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.startCalls >= 3 })
		time.Sleep(100 * time.Millisecond)
		stop()
		if fr.calls.Load() != 0 {
			t.Fatal("job ran without a successful Start")
		}
	})
}

func TestJobFetchedAtCancelGetsFinish(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	var fins []protocol.JobFinish
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/agent/jobs/next":
			json.NewEncoder(w).Encode(protocol.Job{ID: 8, Connection: "a"})
			return
		case strings.HasSuffix(r.URL.Path, "/finish"):
			var f protocol.JobFinish
			json.NewDecoder(r.Body).Decode(&f)
			mu.Lock()
			fins = append(fins, f)
			mu.Unlock()
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	fr := &fakeRunner{}
	l := fast(config.Config{MaxConcurrent: 1}, mk(srv.URL, "t"), fr, nil)
	l.onFetched = cancel // the job arrives just as the agent shuts down
	if err := l.Run(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(fins) != 1 || fins[0].Status != protocol.StatusFailed || fins[0].Error != "agente encerrado" || fr.calls.Load() != 0 {
		t.Fatalf("fins=%+v calls=%d", fins, fr.calls.Load())
	}
}
