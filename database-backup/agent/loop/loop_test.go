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

type server struct {
	t      *testing.T
	mu     sync.Mutex
	jobs   []protocol.Job
	events []string // "start:ID" / "finish:ID"
	bodies map[string]string
	auth   []string
	fins   map[int64]protocol.JobFinish
	active int
	maxAct int
}

func newServer(t *testing.T, jobs ...protocol.Job) (*server, *httptest.Server) {
	s := &server{t: t, jobs: jobs, bodies: map[string]string{}, fins: map[int64]protocol.JobFinish{}}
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
}

func (f *fakeRunner) Run(ctx context.Context, j protocol.Job, _ runner.LogSink) protocol.JobFinish {
	if f.started != nil {
		f.started <- j.ID
	}
	if f.block != nil {
		<-ctx.Done()
		return protocol.JobFinish{Status: protocol.StatusFailed, Error: "x"}
	}
	time.Sleep(f.hold)
	return protocol.JobFinish{Status: protocol.StatusSuccess, SizeBytes: 1}
}

func fast(cfg config.Config, c *client.Client, r JobRunner, cl map[string]dbclient.Client) *Loop {
	return &Loop{Cfg: cfg, Client: c, Runner: r, Clients: cl,
		HeartbeatEvery: time.Hour, BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
		UnauthorizedWait: 20 * time.Millisecond, IdlePause: 5 * time.Millisecond,
		FinishTimeout: time.Second, FinishRetryWait: time.Millisecond}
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
	stop := runLoop(t, fast(cfg, client.New(srv.URL, "tok"), &fakeRunner{}, cl))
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
	stop := runLoop(t, fast(cfg, client.New(srv.URL, "t"), &fakeRunner{hold: 100 * time.Millisecond}, nil))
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
	stop := runLoop(t, fast(cfg, client.New(srv.URL, "t"), &fakeRunner{hold: 100 * time.Millisecond}, nil))
	waitFor(t, "all finished", func() bool { return len(s.snapshot()) >= 6 })
	stop()
	if s.maxAct != 2 {
		t.Fatalf("max concurrent = %d, want 2", s.maxAct)
	}
}

func TestAuthHeader(t *testing.T) {
	s, srv := newServer(t, protocol.Job{ID: 1, Connection: "a"})
	defer srv.Close()
	cfg := config.Config{MaxConcurrent: 1}
	stop := runLoop(t, fast(cfg, client.New(srv.URL, "tok"), &fakeRunner{}, nil))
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
	stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, client.New(srv.URL, "t"), fr, nil))
	<-fr.started
	stop()
	s.mu.Lock()
	defer s.mu.Unlock()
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
	stop := runLoop(t, fast(config.Config{MaxConcurrent: 1}, client.New(srv.URL, "t"), &fakeRunner{}, nil))
	waitFor(t, "polling continues", func() bool { mu.Lock(); defer mu.Unlock(); return calls >= 4 })
	stop()
}
