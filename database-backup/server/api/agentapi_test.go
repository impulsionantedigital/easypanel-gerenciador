package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/testenv"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/auth"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

type env struct {
	st       *store.Store
	srv      *httptest.Server
	mu       sync.Mutex
	finished []store.Job
	done     chan struct{}
}

func newEnv(t *testing.T, longPoll time.Duration) *env {
	t.Helper()
	st, err := store.Open(testenv.PostgresDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{st: st, done: make(chan struct{}, 8)}
	h := NewRouter(Deps{
		Store: st, Now: func() time.Time { return t0 },
		LongPoll: longPoll, PollInterval: 10 * time.Millisecond,
		OnJobFinished: func(j store.Job) {
			e.mu.Lock()
			e.finished = append(e.finished, j)
			e.mu.Unlock()
			e.done <- struct{}{}
		},
	})
	e.srv = httptest.NewServer(h)
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) agent(t *testing.T, name string) (store.Agent, string) {
	t.Helper()
	plain, hash := auth.NewAgentToken()
	a, err := e.st.CreateAgent(name, hash)
	if err != nil {
		t.Fatal(err)
	}
	return a, plain
}

func (e *env) job(t *testing.T, agentID int64, conn string) store.Job {
	t.Helper()
	j, err := e.st.CreateJob(store.Job{AgentID: agentID, Kind: protocol.JobBackup, Connection: conn, Database: "db",
		S3Key: "k/" + conn, Meta: map[string]string{"a": "b"}, CreatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func (e *env) do(t *testing.T, method, path, token, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func want(t *testing.T, resp *http.Response, code int) {
	t.Helper()
	if resp.StatusCode != code {
		t.Fatalf("status = %d, want %d", resp.StatusCode, code)
	}
}

func TestTokens(t *testing.T) {
	p, h := auth.NewAgentToken()
	p2, _ := auth.NewAgentToken()
	if p == p2 || len(p) != 43 || string(auth.HashToken(p)) != string(h) || len(h) != 32 {
		t.Fatal("bad tokens")
	}
}

func TestAgentAuth(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	a, tok := e.agent(t, "a")
	resp := e.do(t, "GET", "/api/agent/jobs/next", "", "")
	want(t, resp, 401)
	var m map[string]string
	json.NewDecoder(resp.Body).Decode(&m)
	if m["error"] != "unauthorized" {
		t.Fatalf("%v", m)
	}
	want(t, e.do(t, "GET", "/api/agent/jobs/next", "bogus", ""), 401)
	want(t, e.do(t, "GET", "/api/agent/jobs/next", tok, ""), 204)
	if err := e.st.RevokeAgent(a.ID); err != nil {
		t.Fatal(err)
	}
	want(t, e.do(t, "GET", "/api/agent/jobs/next", tok, ""), 401)
	want(t, e.do(t, "POST", "/api/agent/heartbeat", tok, `{}`), 401)
}

func TestHeartbeat(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	a, tok := e.agent(t, "a")
	body := `{"agent_version":"1.2","connections":[{"name":"pg","type":"postgres","server_version":"17","databases":["x"]}]}`
	want(t, e.do(t, "POST", "/api/agent/heartbeat", tok, body), 204)
	got, _ := e.st.GetAgent(a.ID)
	if got.Version != "1.2" || got.LastSeen == nil || !got.LastSeen.Equal(t0) || len(got.Inventory) != 1 {
		t.Fatalf("%+v", got)
	}
	ts, _ := e.st.ListTargets()
	if len(ts) != 1 || ts[0].Database != "x" {
		t.Fatalf("%+v", ts)
	}
	want(t, e.do(t, "POST", "/api/agent/heartbeat", tok, `{"agent_version":"1","connections":null}`), 204)
	want(t, e.do(t, "POST", "/api/agent/heartbeat", tok, `{"connections":[{"name":"pg","type":"postgres","databases":null}]}`), 204)
	want(t, e.do(t, "POST", "/api/agent/heartbeat", tok, `{bad`), 400)
}

func TestJobOwnership(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	a, ta := e.agent(t, "a")
	_, tb := e.agent(t, "b")
	e.job(t, a.ID, "c")
	resp := e.do(t, "GET", "/api/agent/jobs/next", ta, "")
	want(t, resp, 200)
	var j protocol.Job
	json.NewDecoder(resp.Body).Decode(&j)
	p := "/api/agent/jobs/" + itoa(j.ID)
	want(t, e.do(t, "POST", p+"/finish", tb, `{"status":"success"}`), 404)
	want(t, e.do(t, "POST", p+"/start", tb, ``), 404)
	want(t, e.do(t, "POST", p+"/log", tb, `{"text":"x"}`), 404)
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.finished) != 0 {
		t.Fatal("OnJobFinished called for foreign job")
	}
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestNextJobLongPoll(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	a, tok := e.agent(t, "a")
	want(t, e.do(t, "GET", "/api/agent/jobs/next", tok, ""), 204)

	e = newEnv(t, 5*time.Second)
	a, tok = e.agent(t, "a")
	go func() {
		time.Sleep(100 * time.Millisecond)
		_, err := e.st.CreateJob(store.Job{AgentID: a.ID, Kind: protocol.JobBackup, Connection: "c", Database: "db",
			S3Key: "k/c", Meta: map[string]string{"a": "b"}, CreatedAt: t0})
		if err != nil {
			t.Error(err)
		}
	}()
	start := time.Now()
	resp := e.do(t, "GET", "/api/agent/jobs/next", tok, "")
	want(t, resp, 200)
	if time.Since(start) > 3*time.Second {
		t.Fatal("did not return promptly")
	}
	var j protocol.Job
	json.NewDecoder(resp.Body).Decode(&j)
	if j.Connection != "c" || j.Database != "db" || j.S3Key != "k/c" || j.Kind != protocol.JobBackup || j.Meta["a"] != "b" {
		t.Fatalf("%+v", j)
	}
	got, _ := e.st.GetJob(j.ID)
	if got.Status != store.StatusRunning {
		t.Fatalf("status %s", got.Status)
	}
}

func TestRunningJobNotRedelivered(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	a, tok := e.agent(t, "a")
	e.job(t, a.ID, "c")
	want(t, e.do(t, "GET", "/api/agent/jobs/next", tok, ""), 200)
	want(t, e.do(t, "GET", "/api/agent/jobs/next", tok, ""), 204)
}

func TestLifecycleAndErrors(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	a, tok := e.agent(t, "a")
	e.job(t, a.ID, "c")
	var j protocol.Job
	resp := e.do(t, "GET", "/api/agent/jobs/next", tok, "")
	want(t, resp, 200)
	json.NewDecoder(resp.Body).Decode(&j)
	p := "/api/agent/jobs/" + itoa(j.ID)

	want(t, e.do(t, "POST", p+"/start", tok, ""), 204)
	want(t, e.do(t, "POST", p+"/log", tok, `{"text":"hello"}`), 204)
	want(t, e.do(t, "POST", p+"/log", tok, `nope`), 400)
	want(t, e.do(t, "POST", p+"/finish", tok, `{"status":"bogus"}`), 400)
	want(t, e.do(t, "POST", p+"/finish", tok, `{"status":"success","size_bytes":9,"sha256":"ab"}`), 204)
	want(t, e.do(t, "POST", p+"/finish", tok, `{"status":"success"}`), 409)
	want(t, e.do(t, "POST", p+"/log", tok, `{"text":"late"}`), 409)
	want(t, e.do(t, "POST", "/api/agent/jobs/999/start", tok, ""), 404)
	want(t, e.do(t, "POST", "/api/agent/jobs/abc/start", tok, ""), 400)

	select {
	case <-e.done:
	case <-time.After(2 * time.Second):
		t.Fatal("OnJobFinished not called")
	}
	time.Sleep(20 * time.Millisecond)
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.finished) != 1 {
		t.Fatalf("OnJobFinished calls = %d", len(e.finished))
	}
	f := e.finished[0]
	if f.ID != j.ID || f.Status != store.StatusSuccess || f.SizeBytes != 9 || f.Sha256 != "ab" || f.Log != "hello" {
		t.Fatalf("%+v", f)
	}
}

func TestBodyLimits(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	a, tok := e.agent(t, "a")
	e.job(t, a.ID, "c")
	var j protocol.Job
	resp := e.do(t, "GET", "/api/agent/jobs/next", tok, "")
	json.NewDecoder(resp.Body).Decode(&j)
	p := "/api/agent/jobs/" + itoa(j.ID)

	big := func(n int) string { return `{"text":"` + strings.Repeat("a", n) + `"}` }
	want(t, e.do(t, "POST", p+"/log", tok, big(256<<10+10)), 413)
	want(t, e.do(t, "POST", p+"/log", tok, big(200<<10)), 204)
	want(t, e.do(t, "POST", p+"/finish", tok, `{"status":"failed","error":"`+strings.Repeat("a", 64<<10)+`"}`), 413)
	hb := `{"agent_version":"` + strings.Repeat("a", 1<<20) + `"}`
	want(t, e.do(t, "POST", "/api/agent/heartbeat", tok, hb), 413)
}

func TestCancelledRequestClaimsNothing(t *testing.T) {
	e := newEnv(t, 5*time.Second)
	a, tok := e.agent(t, "a")
	e.job(t, a.ID, "c")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/api/agent/jobs/next", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
	time.Sleep(100 * time.Millisecond)
	// call the handler directly with a cancelled ctx too
	rec := httptest.NewRecorder()
	r2 := httptest.NewRequest("GET", "/api/agent/jobs/next", nil).WithContext(ctx)
	r2.Header.Set("Authorization", "Bearer "+tok)
	NewRouter(Deps{Store: e.st}).ServeHTTP(rec, r2)
	if rec.Body.Len() != 0 {
		t.Fatalf("wrote %q", rec.Body.String())
	}
	resp := e.do(t, "GET", "/api/agent/jobs/next", tok, "")
	want(t, resp, 200)
}

func TestRevokeDuringLongPoll(t *testing.T) {
	e := newEnv(t, 400*time.Millisecond)
	a, tok := e.agent(t, "a")
	go func() {
		time.Sleep(100 * time.Millisecond)
		if err := e.st.RevokeAgent(a.ID); err != nil {
			t.Error(err)
		}
		e.st.CreateJob(store.Job{AgentID: a.ID, Kind: protocol.JobBackup, Connection: "c", Database: "db", CreatedAt: t0})
	}()
	want(t, e.do(t, "GET", "/api/agent/jobs/next", tok, ""), 204)
	jobs, _ := e.st.ListJobs(store.JobFilter{})
	for _, j := range jobs {
		if j.Status == store.StatusRunning {
			t.Fatal("job claimed after revoke")
		}
	}
}
