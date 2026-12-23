package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/testenv"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/auth"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/scheduler"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

const (
	testPass   = "correct-horse-battery"
	testSecret = "0123456789abcdef0123456789abcdef"
)

type fakeObj struct {
	mu      sync.Mutex
	objects map[string]bool
}

func (f *fakeObj) Upload(context.Context, string, io.Reader, map[string]string) (int64, error) {
	return 0, nil
}
func (f *fakeObj) Delete(context.Context, string) error { return nil }
func (f *fakeObj) Head(_ context.Context, key string) (map[string]string, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.objects[key] {
		return nil, 0, s3store.ErrNotFound
	}
	return nil, 10, nil
}
func (f *fakeObj) ListPrefix(context.Context, string) ([]s3store.Object, error) { return nil, nil }
func (f *fakeObj) PresignGet(_ context.Context, key string, ttl time.Duration) (string, error) {
	return "https://s3.example/" + key + "?ttl=" + ttl.String(), nil
}

type aenv struct {
	st     *store.Store
	srv    *httptest.Server
	s3     *fakeObj
	cookie *http.Cookie
	mu     sync.Mutex
	now    time.Time
}

func (e *aenv) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *aenv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newAdminEnv(t *testing.T) *aenv {
	t.Helper()
	st, err := store.Open(testenv.PostgresDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &aenv{st: st, now: t0}
	adm, err := auth.NewAdmin("admin", testPass, testSecret, true, e.clock)
	if err != nil {
		t.Fatal(err)
	}
	obj := &fakeObj{objects: map[string]bool{}}
	sch := scheduler.New(st, obj, time.UTC, scheduler.Config{Now: e.clock})
	h := NewRouter(Deps{Store: st, Now: e.clock, Admin: adm, Scheduler: sch, S3: obj,
		Web: fstest.MapFS{"index.html": {Data: []byte("<html>spa</html>")}, "app.js": {Data: []byte("js")}}})
	e.s3 = obj
	e.srv = httptest.NewServer(h)
	t.Cleanup(e.srv.Close)
	return e
}

func (e *aenv) do(method, path, body string, cookie *http.Cookie, hdr ...string) *http.Response {
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if method != "GET" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i+1] == "" {
			req.Header.Del(hdr[i])
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		panic(err)
	}
	return resp
}

func (e *aenv) login(t *testing.T) {
	t.Helper()
	resp := e.do("POST", "/api/login", `{"user":"admin","password":"`+testPass+`"}`, nil)
	defer resp.Body.Close()
	want(t, resp, 200)
	for _, c := range resp.Cookies() {
		if c.Name == "session" {
			e.cookie = c
		}
	}
	if e.cookie == nil {
		t.Fatal("no session cookie")
	}
}

func (e *aenv) a(t *testing.T, method, path, body string, code int) []byte {
	t.Helper()
	resp := e.do(method, path, body, e.cookie)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != code {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, code, b)
	}
	return b
}

func errMsg(b []byte) string {
	var m map[string]string
	_ = json.Unmarshal(b, &m)
	return m["error"]
}

// mkJob creates a backup job and drives it to the given result.
func (e *aenv) mkJob(t *testing.T, agentID, targetID int64, key string, created time.Time, fin protocol.JobFinish) store.Job {
	t.Helper()
	j, err := e.st.CreateJob(store.Job{AgentID: agentID, TargetID: &targetID, Kind: protocol.JobBackup,
		Connection: "main", Database: "app", S3Key: key, Meta: map[string]string{"a": "b"}, CreatedAt: created})
	must(t, err)
	c, err := e.st.ClaimNextJob(agentID, t0)
	must(t, err)
	if c == nil || c.ID != j.ID {
		t.Fatalf("claimed %v, want job %d", c, j.ID)
	}
	must(t, e.st.FinishJob(agentID, j.ID, fin, t0))
	j, err = e.st.GetJob(j.ID)
	must(t, err)
	return j
}

// fixture: source agent with a successful backup + a target agent.
type fixture struct {
	src, dst store.Agent
	target   store.Target
	backup   store.Job
}

func (e *aenv) fixture(t *testing.T) fixture {
	t.Helper()
	src, err := e.st.CreateAgent("src", []byte("h1"))
	must(t, err)
	dst, err := e.st.CreateAgent("dst", []byte("h2"))
	must(t, err)
	inv := []protocol.Connection{{Name: "main", Type: protocol.DBPostgres, Databases: []string{"app"}}}
	must(t, e.st.TouchAgentAt(src.ID, "1", inv, t0))
	must(t, e.st.TouchAgentAt(dst.ID, "1", append(inv, protocol.Connection{Name: "my", Type: protocol.DBMySQL, Databases: []string{"x"}},
		protocol.Connection{Name: "broken", Type: protocol.DBPostgres, Error: "boom"}), t0))
	must(t, e.st.SyncTargets(src.ID, inv))
	ts, err := e.st.ListTargets()
	must(t, err)
	j := e.mkJob(t, src.ID, ts[0].ID, "src/main/app/k.sql.gz", t0,
		protocol.JobFinish{Status: "success", SizeBytes: 10, Sha256: strings.Repeat("a", 64)})
	e.s3.objects[j.S3Key] = true
	return fixture{src: src, dst: dst, target: ts[0], backup: j}
}

func TestLoginRateLimit(t *testing.T) {
	e := newAdminEnv(t)
	for i := 0; i < 5; i++ {
		resp := e.do("POST", "/api/login", `{"user":"admin","password":"wrong"}`, nil)
		want(t, resp, 401)
		resp.Body.Close()
	}
	resp := e.do("POST", "/api/login", `{"user":"admin","password":"`+testPass+`"}`, nil)
	want(t, resp, 429)
	resp.Body.Close()
	// another client IP is unaffected
	resp = e.do("POST", "/api/login", `{"user":"admin","password":"`+testPass+`"}`, nil, "X-Forwarded-For", "9.9.9.9")
	want(t, resp, 200)
	resp.Body.Close()
}

func TestRateLimitUsesLastForwardedEntry(t *testing.T) {
	e := newAdminEnv(t)
	for i := 0; i < 5; i++ { // spoofed first entries must not dodge the limit
		resp := e.do("POST", "/api/login", `{"user":"x","password":"y"}`, nil, "X-Forwarded-For", "1.1.1."+string(rune('0'+i))+", 7.7.7.7")
		resp.Body.Close()
	}
	resp := e.do("POST", "/api/login", `{"user":"admin","password":"`+testPass+`"}`, nil, "X-Forwarded-For", "8.8.8.8, 7.7.7.7")
	want(t, resp, 429)
	resp.Body.Close()
}

func TestSessionCookieAttributes(t *testing.T) {
	e := newAdminEnv(t)
	resp := e.do("POST", "/api/login", `{"user":"admin","password":"`+testPass+`"}`, nil, "X-Forwarded-Proto", "https")
	defer resp.Body.Close()
	c := resp.Cookies()[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 7*24*3600 {
		t.Fatalf("%+v", c)
	}
	resp2 := e.do("POST", "/api/login", `{"user":"admin","password":"`+testPass+`"}`, nil, "X-Forwarded-For", "2.2.2.2")
	defer resp2.Body.Close()
	if resp2.Cookies()[0].Secure {
		t.Fatal("secure over plain http")
	}
	// tampered cookie rejected
	bad := &http.Cookie{Name: "session", Value: c.Value + "x"}
	r := e.do("GET", "/api/me", "", bad)
	want(t, r, 401)
	r.Body.Close()
}

func TestNewAdminValidation(t *testing.T) {
	if _, err := auth.NewAdmin("a", "short", testSecret, true, nil); err == nil {
		t.Fatal("short password accepted")
	}
	if _, err := auth.NewAdmin("a", testPass, "short", true, nil); err == nil {
		t.Fatal("short secret accepted")
	}
}

func TestAdminRequiresSession(t *testing.T) {
	e := newAdminEnv(t)
	for _, p := range []string{"/api/admin/agents", "/api/admin/targets", "/api/admin/jobs", "/api/admin/dashboard", "/api/me"} {
		resp := e.do("GET", p, "", nil)
		want(t, resp, 401)
		resp.Body.Close()
	}
	resp := e.do("POST", "/api/admin/agents", `{"name":"x"}`, nil)
	want(t, resp, 401)
	resp.Body.Close()
}

func TestCSRFRequiresJSON(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	for _, p := range []string{"/api/admin/agents", "/api/login", "/api/logout"} {
		resp := e.do("POST", p, "name=x", e.cookie, "Content-Type", "application/x-www-form-urlencoded")
		want(t, resp, 415)
		resp.Body.Close()
	}
	resp := e.do("POST", "/api/admin/agents", `{"name":"x"}`, e.cookie, "Content-Type", "")
	want(t, resp, 415)
	resp.Body.Close()
}

func TestSecurityHeadersAndSPA(t *testing.T) {
	e := newAdminEnv(t)
	for _, p := range []string{"/", "/app.js", "/some/route", "/api/me"} {
		resp := e.do("GET", p, "", nil)
		resp.Body.Close()
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("X-Frame-Options") != "DENY" ||
			resp.Header.Get("Referrer-Policy") != "no-referrer" ||
			resp.Header.Get("Content-Security-Policy") != "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'" {
			t.Fatalf("%s: headers %v", p, resp.Header)
		}
	}
	resp := e.do("GET", "/some/route", "", nil)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "spa") {
		t.Fatalf("fallback: %d %s", resp.StatusCode, b)
	}
	resp = e.do("GET", "/app.js", "", nil)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "js" {
		t.Fatalf("%s", b)
	}
	resp = e.do("GET", "/api/nope", "", nil)
	want(t, resp, 404)
	resp.Body.Close()
}

func TestCreateAgentReturnsTokenOnce(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	b := e.a(t, "POST", "/api/admin/agents", `{"name":"srv-1"}`, 201)
	var out struct {
		Agent map[string]any `json:"agent"`
		Token string         `json:"token"`
		Env   string         `json:"env"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.Token == "" || !strings.Contains(out.Env, "AGENT_TOKEN="+out.Token) ||
		!strings.Contains(out.Env, "CENTRAL_URL=http://127.0.0.1") || !strings.Contains(out.Env, "DB_1_NAME=") ||
		!strings.Contains(out.Env, "AWS_SECRET_ACCESS_KEY=") {
		t.Fatalf("%+v", out)
	}
	list := string(e.a(t, "GET", "/api/admin/agents", "", 200))
	if strings.Contains(list, out.Token) || strings.Contains(strings.ToLower(list), "token") || !strings.Contains(list, "srv-1") {
		t.Fatalf("list leaks token: %s", list)
	}
	// duplicate -> 409
	b = e.a(t, "POST", "/api/admin/agents", `{"name":"srv-1"}`, 409)
	if errMsg(b) == "" {
		t.Fatal("no message")
	}
	// token works for the agent api
	req, _ := http.NewRequest("POST", e.srv.URL+"/api/agent/heartbeat", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+out.Token)
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	want(t, resp, 204)
}

func TestCreateAgentPublicURLAndProto(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	resp := e.do("POST", "/api/admin/agents", `{"name":"p"}`, e.cookie, "X-Forwarded-Proto", "https", "X-Forwarded-Host", "")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `CENTRAL_URL=https://127.0.0.1`) {
		t.Fatalf("%s", b)
	}
}

func TestAgentNameValidation(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	for _, n := range []string{"", "a b", "a/b", strings.Repeat("a", 65), "ñ", "x\n"} {
		body, _ := json.Marshal(map[string]string{"name": n})
		b := e.a(t, "POST", "/api/admin/agents", string(body), 400)
		if errMsg(b) == "" {
			t.Fatalf("%q: no message", n)
		}
	}
	e.a(t, "POST", "/api/admin/agents", `{"name":"ok.name_1-2"}`, 201)
}

func TestAgentOnlineAndRevoke(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	f := e.fixture(t)
	list := e.a(t, "GET", "/api/admin/agents", "", 200)
	var ags []agentDTO
	json.Unmarshal(list, &ags)
	if len(ags) != 2 || !ags[0].Online || len(ags[1].Connections) != 3 {
		t.Fatalf("%s", list)
	}
	e.a(t, "POST", "/api/admin/agents/"+itoa(f.src.ID)+"/revoke", "", 204)
	json.Unmarshal(e.a(t, "GET", "/api/admin/agents", "", 200), &ags)
	if !ags[0].Revoked || ags[0].Online {
		t.Fatalf("%+v", ags[0])
	}
	e.a(t, "POST", "/api/admin/agents/999/revoke", "", 404)
}

func TestUpdateTargetInvalidCron(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	f := e.fixture(t)
	p := "/api/admin/targets/" + itoa(f.target.ID)
	b := e.a(t, "PUT", p, `{"enabled":true,"cron":"not a cron","folder_tpl":"","retention":5}`, 400)
	if !strings.HasPrefix(errMsg(b), "cron inválido") {
		t.Fatalf("%s", b)
	}
	got, err := e.st.GetTarget(f.target.ID)
	must(t, err)
	if got != f.target {
		t.Fatalf("target changed: %+v", got)
	}
	e.a(t, "PUT", p, `{"enabled":true,"cron":"0 2 * * *","folder_tpl":"{servidor}/x/{banco}","retention":5}`, 200)
	got, err = e.st.GetTarget(f.target.ID)
	must(t, err)
	if !got.Enabled || got.Cron != "0 2 * * *" || got.Retention != 5 {
		t.Fatalf("%+v", got)
	}
	var d struct {
		Upcoming []upcomingDTO `json:"upcoming"`
	}
	must(t, json.Unmarshal(e.a(t, "GET", "/api/admin/dashboard", "", 200), &d))
	if len(d.Upcoming) != 1 || d.Upcoming[0].Database != "app" || d.Upcoming[0].AgentName != "src" {
		t.Fatalf("%+v", d)
	}
	ts := e.a(t, "GET", "/api/admin/targets", "", 200)
	if !strings.Contains(string(ts), `"agent_name":"src"`) {
		t.Fatalf("%s", ts)
	}
}

func TestUpdateTargetValidation(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	f := e.fixture(t)
	p := "/api/admin/targets/" + itoa(f.target.ID)
	bad := []string{
		`{"cron":"0 2 * * *","retention":0}`,
		`{"cron":"0 2 * * *","retention":1001}`,
		`{"cron":"0 2 * * *","retention":3,"folder_tpl":"{foo}/x"}`,
		`{"cron":"0 2 * * *","retention":3,"folder_tpl":"a/../b"}`,
		`{"cron":"0 2 * * *","retention":3,"folder_tpl":"/abs"}`,
		`{"cron":"0 2 * * *","retention":3,"folder_tpl":"_central/x"}`,
		`{"cron":"0 2 * * *","retention":3,"folder_tpl":"a{servidor"}`,
		`{"cron":"0 2 * * *","retention":3,"folder_tpl":"` + strings.Repeat("a", 201) + `"}`,
		`{"enabled":true,"cron":"","retention":3}`,
	}
	for _, body := range bad {
		b := e.a(t, "PUT", p, body, 400)
		if errMsg(b) == "" {
			t.Fatalf("%s: no message", body)
		}
	}
	e.a(t, "PUT", p, `{"cron":"0 2 * * *","retention":3,"folder_tpl":"{servidor}/{conexao}/{banco}"}`, 200)
	e.a(t, "PUT", p, `{"cron":"0 2 * * *","retention":1000,"folder_tpl":""}`, 200)
	e.a(t, "PUT", "/api/admin/targets/9999", `{"cron":"0 2 * * *","retention":3}`, 404)
}

func TestRunTarget(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	f := e.fixture(t)
	p := "/api/admin/targets/" + itoa(f.target.ID) + "/run"
	b := e.a(t, "POST", p, "", 202)
	if !strings.Contains(string(b), `"status":"pending"`) {
		t.Fatalf("%s", b)
	}
	b1 := e.a(t, "POST", p, "", 409)
	e.a(t, "POST", "/api/admin/agents/"+itoa(f.src.ID)+"/revoke", "", 204)
	// revoking fails the pending job, so the target is now unavailable (revoked agent)
	b2 := e.a(t, "POST", p, "", 409)
	if errMsg(b1) == errMsg(b2) || errMsg(b1) == "" {
		t.Fatalf("messages not distinct: %q %q", errMsg(b1), errMsg(b2))
	}
}

func TestJobsListAndGet(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	f := e.fixture(t)
	list := string(e.a(t, "GET", "/api/admin/jobs?agent_id="+itoa(f.src.ID)+"&status=success&kind=backup&limit=5&from=2020-01-01T00:00:00Z", "", 200))
	if !strings.Contains(list, `"agent_name":"src"`) || strings.Contains(list, `"log"`) {
		t.Fatalf("%s", list)
	}
	none := string(e.a(t, "GET", "/api/admin/jobs?status=failed", "", 200))
	if strings.TrimSpace(none) != "[]" {
		t.Fatalf("%s", none)
	}
	e.a(t, "GET", "/api/admin/jobs?from=yesterday", "", 400)
	one := string(e.a(t, "GET", "/api/admin/jobs/"+itoa(f.backup.ID), "", 200))
	if !strings.Contains(one, `"log"`) {
		t.Fatalf("%s", one)
	}
	e.a(t, "GET", "/api/admin/jobs/9999", "", 404)
}

func TestDownload(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	f := e.fixture(t)
	resp := e.do("GET", "/api/admin/jobs/"+itoa(f.backup.ID)+"/download", "", e.cookie)
	resp.Body.Close()
	want(t, resp, 302)
	if loc := resp.Header.Get("Location"); loc != "https://s3.example/src/main/app/k.sql.gz?ttl=15m0s" {
		t.Fatalf("location %q", loc)
	}
	if err := e.st.MarkDeleted(f.backup.ID, t0); err != nil {
		t.Fatal(err)
	}
	e.a(t, "GET", "/api/admin/jobs/"+itoa(f.backup.ID)+"/download", "", 404)
	e.a(t, "GET", "/api/admin/jobs/9999/download", "", 404)
}

func TestRestoreValidation(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	f := e.fixture(t)
	path := "/api/admin/jobs/" + itoa(f.backup.ID) + "/restore"
	body := func(agent int64, conn, db, confirm string) string {
		b, _ := json.Marshal(map[string]any{"agent_id": agent, "connection": conn, "database": db, "confirm": confirm})
		return string(b)
	}
	failed := e.mkJob(t, f.src.ID, f.target.ID, "k2", t0, protocol.JobFinish{Status: "failed", Error: "x"})
	nosha := e.mkJob(t, f.src.ID, f.target.ID, "k3", t0, protocol.JobFinish{Status: "success", SizeBytes: 1})
	e.s3.objects["k3"] = true
	rev, err := e.st.CreateAgent("rev", []byte("h3"))
	must(t, err)
	must(t, e.st.TouchAgentAt(rev.ID, "1", []protocol.Connection{{Name: "main", Type: protocol.DBPostgres}}, t0))
	must(t, e.st.RevokeAgentAt(rev.ID, t0))

	long := strings.Repeat("a", 65)
	cases := []struct {
		name, path, body string
		code             int
		msg              string
	}{
		{"confirm mismatch", path, body(f.dst.ID, "main", "app", "other"), 400, "confirmação"},
		{"failed source", "/api/admin/jobs/" + itoa(failed.ID) + "/restore", body(f.dst.ID, "main", "app", "app"), 400, "sucesso"},
		{"no sha", "/api/admin/jobs/" + itoa(nosha.ID) + "/restore", body(f.dst.ID, "main", "app", "app"), 400, "SHA-256"},
		{"source missing", "/api/admin/jobs/9999/restore", body(f.dst.ID, "main", "app", "app"), 404, "origem"},
		{"agent missing", path, body(9999, "main", "app", "app"), 404, "agente de destino"},
		{"agent revoked", path, body(rev.ID, "main", "app", "app"), 400, "revogado"},
		{"unknown connection", path, body(f.dst.ID, "nope", "app", "app"), 400, "inventário"},
		{"connection with error", path, body(f.dst.ID, "broken", "app", "app"), 400, "com erro"},
		{"db type mismatch", path, body(f.dst.ID, "my", "app", "app"), 400, "tipo de banco"},
		{"system db", path, body(f.dst.ID, "main", "postgres", "postgres"), 400, "banco de sistema"},
		{"system db case", path, body(f.dst.ID, "main", "Template0", "Template0"), 400, "banco de sistema"},
		{"leading dash", path, body(f.dst.ID, "main", "-x", "-x"), 400, "'-'"},
		{"control char", path, body(f.dst.ID, "main", "a\nb", "a\nb"), 400, "controle"},
		{"empty db", path, body(f.dst.ID, "main", "", ""), 400, "1 a 64"},
		{"too long", path, body(f.dst.ID, "main", long, long), 400, "1 a 64"},
		{"leading space", path, body(f.dst.ID, "main", " app", " app"), 400, "espaços"},
		{"trailing space", path, body(f.dst.ID, "main", "app ", "app "), 400, "espaços"},
	}
	for _, c := range cases {
		b := e.a(t, "POST", c.path, c.body, c.code)
		if !strings.Contains(errMsg(b), c.msg) {
			t.Errorf("%s: message %q does not contain %q", c.name, errMsg(b), c.msg)
		}
	}
	// S3 object missing
	delete(e.s3.objects, f.backup.S3Key)
	b := e.a(t, "POST", path, body(f.dst.ID, "main", "app", "app"), 400)
	if !strings.Contains(errMsg(b), "S3") {
		t.Fatalf("%s", b)
	}
	e.s3.objects[f.backup.S3Key] = true
	// deleted source
	must(t, e.st.MarkDeleted(f.backup.ID, t0))
	b = e.a(t, "POST", path, body(f.dst.ID, "main", "app", "app"), 400)
	if !strings.Contains(errMsg(b), "removido") {
		t.Fatalf("%s", b)
	}
	// no job was created by any failed attempt
	jobs, err := e.st.ListJobs(store.JobFilter{Kind: "restore"})
	must(t, err)
	if len(jobs) != 0 {
		t.Fatalf("restore jobs created: %d", len(jobs))
	}
	// success
	f2 := e.fixture2(t)
	out := e.a(t, "POST", "/api/admin/jobs/"+itoa(f2.ID)+"/restore", body(f.dst.ID, "main", "Loja-2", "Loja-2"), 201)
	var dto jobDTO
	json.Unmarshal(out, &dto)
	j, err := e.st.GetJob(dto.ID)
	must(t, err)
	if j.Kind != protocol.JobRestore || j.Status != store.StatusPending || j.AgentID != f.dst.ID || j.S3Key != f2.S3Key ||
		j.Sha256 != f2.Sha256 || j.TargetID != nil || j.Database != "Loja-2" || j.Connection != "main" || j.Trigger != "manual" {
		t.Fatalf("%+v", j)
	}
}

// fixture2 adds a second verified backup on the same target.
func (e *aenv) fixture2(t *testing.T) store.Job {
	t.Helper()
	ts, err := e.st.ListTargets()
	must(t, err)
	j := e.mkJob(t, ts[0].AgentID, ts[0].ID, "good", t0, protocol.JobFinish{Status: "success", SizeBytes: 1, Sha256: strings.Repeat("b", 64)})
	e.s3.objects["good"] = true
	return j
}

func TestDashboard(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	f := e.fixture(t)
	e.mkJob(t, f.src.ID, f.target.ID, "z", t0, protocol.JobFinish{Status: "failed", Error: "x"})
	e.mkJob(t, f.src.ID, f.target.ID, "old", t0.Add(-48*time.Hour), protocol.JobFinish{Status: "failed", Error: "x"})
	var d struct {
		Failures int             `json:"failures_24h"`
		On       int             `json:"agents_online"`
		Off      int             `json:"agents_offline"`
		Recent   []jobDTO        `json:"recent_jobs"`
		Upcoming json.RawMessage `json:"upcoming"`
	}
	b := e.a(t, "GET", "/api/admin/dashboard", "", 200)
	must(t, json.Unmarshal(b, &d))
	if d.On != 2 || d.Off != 0 || d.Failures != 1 || len(d.Recent) != 3 || string(d.Upcoming) != "[]" || strings.Contains(string(b), `"log"`) {
		t.Fatalf("%s", b)
	}
}

func TestLogoutClearsSession(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	e.a(t, "GET", "/api/me", "", 200)
	resp := e.do("POST", "/api/logout", "", e.cookie)
	resp.Body.Close()
	want(t, resp, 204)
	if c := resp.Cookies(); len(c) != 1 || c[0].MaxAge >= 0 {
		t.Fatalf("%+v", c)
	}
}

func TestSessionExpires(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	e.a(t, "GET", "/api/me", "", 200)
	e.advance(7*24*time.Hour - time.Minute)
	e.a(t, "GET", "/api/me", "", 200)
	e.advance(2 * time.Minute)
	e.a(t, "GET", "/api/me", "", 401)
	e.a(t, "GET", "/api/admin/agents", "", 401)
}

func TestSessionBoundToPassword(t *testing.T) {
	a1, err := auth.NewAdmin("admin", testPass, testSecret, true, nil)
	must(t, err)
	a2, err := auth.NewAdmin("admin", testPass+"-changed", testSecret, true, nil)
	must(t, err)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	a1.SetSession(rec, req)
	req.AddCookie(rec.Result().Cookies()[0])
	if !a1.Valid(req) || a2.Valid(req) {
		t.Fatal("session must be valid only for the password it was issued under")
	}
}

func TestRateLimitWindowExpires(t *testing.T) {
	e := newAdminEnv(t)
	for i := 0; i < 5; i++ {
		resp := e.do("POST", "/api/login", `{"user":"admin","password":"wrong"}`, nil)
		want(t, resp, 401)
		resp.Body.Close()
	}
	resp := e.do("POST", "/api/login", `{"user":"admin","password":"wrong"}`, nil)
	want(t, resp, 429)
	resp.Body.Close()
	e.advance(15*time.Minute + time.Second)
	resp = e.do("POST", "/api/login", `{"user":"admin","password":"`+testPass+`"}`, nil)
	want(t, resp, 200)
	resp.Body.Close()
}

func TestRateLimitResetOnSuccess(t *testing.T) {
	e := newAdminEnv(t)
	for round := 0; round < 3; round++ {
		for i := 0; i < 4; i++ {
			resp := e.do("POST", "/api/login", `{"user":"admin","password":"wrong"}`, nil)
			want(t, resp, 401)
			resp.Body.Close()
		}
		resp := e.do("POST", "/api/login", `{"user":"admin","password":"`+testPass+`"}`, nil)
		want(t, resp, 200)
		resp.Body.Close()
	}
}

func TestAgentTokenCannotUseAdminAPI(t *testing.T) {
	e := newAdminEnv(t)
	plain, hash := auth.NewAgentToken()
	_, err := e.st.CreateAgent("a", hash)
	must(t, err)
	for _, p := range []string{"/api/admin/agents", "/api/admin/jobs", "/api/me"} {
		resp := e.do("GET", p, "", nil, "Authorization", "Bearer "+plain)
		want(t, resp, 401)
		resp.Body.Close()
	}
}

func TestSPATraversal(t *testing.T) {
	e := newAdminEnv(t)
	for _, p := range []string{"/../go.mod", "/%2e%2e/go.mod", "/..%2fgo.mod", "/a/../../go.mod", "/%2e%2e/%2e%2e/etc/passwd"} {
		resp := e.do("GET", p, "", nil)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 200 && !strings.Contains(string(b), "spa") {
			t.Fatalf("%s served %q", p, b)
		}
		if strings.Contains(string(b), "module ") {
			t.Fatalf("%s leaked a file", p)
		}
	}
}

func TestLongPollReturnsOnServerContextCancel(t *testing.T) {
	st, err := store.Open(testenv.PostgresDSN(t))
	must(t, err)
	defer st.Close()
	plain, hash := auth.NewAgentToken()
	_, err = st.CreateAgent("a", hash)
	must(t, err)
	base, cancel := context.WithCancel(context.Background())
	srv := httptest.NewUnstartedServer(NewRouter(Deps{Store: st, LongPoll: time.Minute, PollInterval: 10 * time.Millisecond}))
	srv.Config.BaseContext = func(net.Listener) context.Context { return base }
	srv.Start()
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/agent/jobs/next", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != 204 || time.Since(start) > 5*time.Second {
		t.Fatalf("status %d after %v", resp.StatusCode, time.Since(start))
	}
}

func TestFinishHookTrackedByWaitGroup(t *testing.T) {
	e := newEnv(t, 50*time.Millisecond)
	st := e.st
	var wg sync.WaitGroup
	release := make(chan struct{})
	ran := make(chan struct{})
	h := NewRouter(Deps{Store: st, Now: func() time.Time { return t0 }, Hooks: &wg,
		OnJobFinished: func(store.Job) { <-release; close(ran) }})
	srv := httptest.NewServer(h)
	defer srv.Close()
	a, tok := e.agent(t, "hk")
	j := e.job(t, a.ID, "c")
	_, err := st.ClaimNextJob(a.ID, t0)
	must(t, err)
	req, _ := http.NewRequest("POST", srv.URL+"/api/agent/jobs/"+itoa(j.ID)+"/finish", strings.NewReader(`{"status":"failed","error":"x"}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	resp.Body.Close()
	want(t, resp, 204)
	waited := make(chan struct{})
	go func() { wg.Wait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("Wait returned while the hook was running")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after the hook finished")
	}
	<-ran
}

func TestSPAMissingIndexReturns503(t *testing.T) {
	st, err := store.Open(testenv.PostgresDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	adm, err := auth.NewAdmin("admin", testPass, testSecret, true, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	obj := &fakeObj{objects: map[string]bool{}}
	sch := scheduler.New(st, obj, time.UTC, scheduler.Config{})
	h := NewRouter(Deps{Store: st, Admin: adm, Scheduler: sch, S3: obj, Web: fstest.MapFS{".gitkeep": {Data: nil}}})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/servidores")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || string(b) != "Interface não compilada" {
		t.Fatalf("got %d %q", resp.StatusCode, b)
	}
}

func TestMeReportsTimezone(t *testing.T) {
	e := newAdminEnv(t)
	e.login(t)
	b := e.a(t, "GET", "/api/me", "", 200)
	if !strings.Contains(string(b), `"tz":"UTC"`) || !strings.Contains(string(b), `"user":"admin"`) {
		t.Fatalf("me: %s", b)
	}
}
