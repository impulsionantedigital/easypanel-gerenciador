package store

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

var t0 = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func newAgent(t *testing.T, s *Store) Agent {
	t.Helper()
	a, err := s.CreateAgent("a", []byte("hash"+t.Name()))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func conn(name string, dbs ...string) protocol.Connection {
	return protocol.Connection{Name: name, Type: protocol.DBPostgres, Databases: dbs}
}

func TestOpenIdempotentAndAgents(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.CreateAgent("ag", []byte("h1"))
	s.Close()
	s, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.AgentByTokenHash([]byte("h1"))
	if err != nil || got.ID != a.ID || got.LastSeen != nil {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.AgentByTokenHash([]byte("nope")); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.GetAgent(99); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := s.TouchAgentAt(a.ID, "v1", []protocol.Connection{conn("pg", "app")}, t0); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetAgent(a.ID)
	if got.Version != "v1" || len(got.Inventory) != 1 || !got.LastSeen.Equal(t0) || got.LastSeen.Location() != time.UTC {
		t.Fatalf("%+v", got)
	}
	if err := s.RevokeAgent(a.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetAgent(a.ID)
	if !got.Revoked {
		t.Fatal("not revoked")
	}
}

func TestSyncTargetsMarksMissing(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.SyncTargets(a.ID, []protocol.Connection{conn("pg", "app", "crm")}))
	ts, _ := s.ListTargets()
	if len(ts) != 2 || ts[0].Enabled || ts[0].Retention != 7 || ts[0].Cron != "0 2 * * *" || ts[0].DBType != protocol.DBPostgres {
		t.Fatalf("%+v", ts)
	}
	must(s.SyncTargets(a.ID, []protocol.Connection{conn("pg", "app")}))
	ts, _ = s.ListTargets()
	if !ts[1].Missing || ts[0].Missing {
		t.Fatalf("%+v", ts)
	}
	// connection with error leaves everything unchanged
	must(s.SyncTargets(a.ID, []protocol.Connection{{Name: "pg", Error: "down"}}))
	ts2, _ := s.ListTargets()
	if !ts2[1].Missing || ts2[0].Missing {
		t.Fatalf("error conn changed targets: %+v", ts2)
	}
	must(s.SyncTargets(a.ID, []protocol.Connection{conn("pg", "app", "crm")}))
	ts, _ = s.ListTargets()
	if len(ts) != 2 || ts[0].Missing || ts[1].Missing {
		t.Fatalf("%+v", ts)
	}
	// whole connection vanished
	must(s.SyncTargets(a.ID, nil))
	ts, _ = s.ListTargets()
	if !ts[0].Missing || !ts[1].Missing {
		t.Fatalf("%+v", ts)
	}
	// update keeps Missing/identity
	tg := ts[0]
	tg.Enabled, tg.Retention, tg.Cron, tg.FolderTpl = true, 3, "0 3 * * *", "x/{db}"
	must(s.UpdateTarget(tg))
	g, err := s.GetTarget(tg.ID)
	if err != nil || !g.Enabled || g.Retention != 3 || g.FolderTpl != "x/{db}" {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := s.GetTarget(999); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func mkJob(t *testing.T, s *Store, agent int64, connName string, at time.Time) Job {
	t.Helper()
	j, err := s.CreateJob(Job{AgentID: agent, Kind: protocol.JobBackup, Connection: connName, Database: "app", CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestCreateJobMetaJobID(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	j, err := s.CreateJob(Job{AgentID: a.ID, Kind: protocol.JobBackup, Connection: "pg", Database: "app", Meta: map[string]string{"k": "v"}})
	if err != nil {
		t.Fatal(err)
	}
	if j.Meta["job-id"] != "1" || j.Meta["k"] != "v" || j.Status != StatusPending || j.CreatedAt.Location() != time.UTC {
		t.Fatalf("%+v", j)
	}
	g, _ := s.GetJob(j.ID)
	if g.Meta["job-id"] != "1" {
		t.Fatalf("%+v", g)
	}
	j2, _ := s.CreateJob(Job{AgentID: a.ID, Kind: protocol.JobRestore, Connection: "pg", Database: "app"})
	if j2.Meta != nil {
		t.Fatalf("meta should stay nil: %+v", j2.Meta)
	}
	if _, err := s.GetJob(77); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestClaimNextJobAtomic(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	mkJob(t, s, a.ID, "pg", t0)
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j, err := s.ClaimNextJob(a.ID, t0)
			if err != nil {
				t.Error(err)
				return
			}
			if j != nil {
				mu.Lock()
				got++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if got != 1 {
		t.Fatalf("claimed %d", got)
	}
}

func TestClaimSkipsBusyConnectionAndOrder(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	b, _ := s.CreateAgent("b", []byte("hb"))
	j1 := mkJob(t, s, a.ID, "pg", t0)
	j2 := mkJob(t, s, a.ID, "pg", t0.Add(time.Second))
	j3 := mkJob(t, s, a.ID, "my", t0.Add(2*time.Second))
	mkJob(t, s, b.ID, "pg", t0)
	c, _ := s.ClaimNextJob(a.ID, t0)
	if c == nil || c.ID != j1.ID || c.Status != StatusRunning || !c.StartedAt.Equal(t0) || !c.LastActivity.Equal(t0) {
		t.Fatalf("%+v", c)
	}
	c, _ = s.ClaimNextJob(a.ID, t0)
	if c == nil || c.ID != j3.ID {
		t.Fatalf("expected j3 (pg busy), got %+v", c)
	}
	if c, _ = s.ClaimNextJob(a.ID, t0); c != nil {
		t.Fatalf("expected nil, got %+v", c)
	}
	if err := s.FinishJob(j1.ID, protocol.JobFinish{Status: protocol.StatusSuccess}, t0); err != nil {
		t.Fatal(err)
	}
	if c, _ = s.ClaimNextJob(a.ID, t0); c == nil || c.ID != j2.ID {
		t.Fatalf("expected j2, got %+v", c)
	}
}

func TestFinishAndStart(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	j := mkJob(t, s, a.ID, "pg", t0)
	fin := protocol.JobFinish{Status: protocol.StatusSuccess, SizeBytes: 10, Sha256: "ab"}
	if err := s.FinishJob(j.ID, fin, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending finish: %v", err)
	}
	if err := s.StartJob(j.ID, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending start: %v", err)
	}
	if err := s.FinishJob(555, fin, t0); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	s.ClaimNextJob(a.ID, t0)
	if err := s.StartJob(j.ID, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishJob(j.ID, fin, t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	g, _ := s.GetJob(j.ID)
	if g.Status != StatusSuccess || g.SizeBytes != 10 || g.Sha256 != "ab" || !g.FinishedAt.Equal(t0.Add(2*time.Minute)) || !g.LastActivity.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("%+v", g)
	}
	if err := s.FinishJob(j.ID, fin, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("double finish: %v", err)
	}
}

func TestExpireAndStale(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	old := mkJob(t, s, a.ID, "x", t0.Add(-2*time.Hour))
	stale := mkJob(t, s, a.ID, "y", t0.Add(-3*time.Hour))
	fresh := mkJob(t, s, a.ID, "z", t0.Add(-3*time.Hour))
	// claim stale and fresh at different times
	s.db.Exec(`UPDATE jobs SET status='running', last_activity=? WHERE id=?`, ms(t0.Add(-time.Hour)), stale.ID)
	s.db.Exec(`UPDATE jobs SET status='running', last_activity=? WHERE id=?`, ms(t0.Add(-time.Second)), fresh.ID)
	n, err := s.ExpirePending(t0.Add(-time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	n, err = s.FailStale(t0.Add(-10 * time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	o, _ := s.GetJob(old.ID)
	st, _ := s.GetJob(stale.ID)
	fr, _ := s.GetJob(fresh.ID)
	if o.Status != StatusExpired || st.Status != StatusFailed || st.Error != "agente parou de responder" || st.FinishedAt == nil || fr.Status != StatusRunning {
		t.Fatalf("%+v %+v %+v", o, st, fr)
	}
}

func TestAppendLogUpdatesActivity(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	j := mkJob(t, s, a.ID, "pg", t0)
	s.ClaimNextJob(a.ID, t0)
	if err := s.AppendLog(j.ID, "hello\n", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendLog(j.ID, "", t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	g, _ := s.GetJob(j.ID)
	if g.Log != "hello\n" || !g.LastActivity.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("%+v", g)
	}
	if err := s.AppendLog(404, "x", t0); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestAppendLogCap(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	j := mkJob(t, s, a.ID, "pg", t0)
	chunk := strings.Repeat("a", 1<<20)
	for i := 0; i < 3; i++ {
		if err := s.AppendLog(j.ID, chunk, t0); err != nil {
			t.Fatal(err)
		}
	}
	s.AppendLog(j.ID, "END", t0)
	g, _ := s.GetJob(j.ID)
	if len(g.Log) != maxLogBytes || !strings.HasPrefix(g.Log, truncMarker) || !strings.HasSuffix(g.Log, "END") || strings.Count(g.Log, "truncado") != 1 {
		t.Fatalf("len=%d prefix=%q", len(g.Log), g.Log[:30])
	}
}

func TestListFilterAndBackups(t *testing.T) {
	s := newStore(t)
	a := newAgent(t, s)
	s.SyncTargets(a.ID, []protocol.Connection{conn("pg", "app")})
	ts, _ := s.ListTargets()
	tid := ts[0].ID
	var ids []int64
	for i := 0; i < 3; i++ {
		j, _ := s.CreateJob(Job{AgentID: a.ID, TargetID: &tid, Kind: protocol.JobBackup, Connection: "pg", Database: "app", CreatedAt: t0.Add(time.Duration(i) * time.Hour)})
		ids = append(ids, j.ID)
	}
	if ok, _ := s.HasActiveBackup(tid); !ok {
		t.Fatal("expected active")
	}
	for _, id := range ids {
		s.db.Exec(`UPDATE jobs SET status='success' WHERE id=?`, id)
	}
	if ok, _ := s.HasActiveBackup(tid); ok {
		t.Fatal("no active expected")
	}
	if err := s.MarkDeleted(ids[1], t0); err != nil {
		t.Fatal(err)
	}
	sb, _ := s.SuccessfulBackups(tid)
	if len(sb) != 2 || sb[0].ID != ids[2] || sb[1].ID != ids[0] {
		t.Fatalf("%+v", sb)
	}
	all, _ := s.ListJobs(JobFilter{})
	if len(all) != 3 || all[0].ID != ids[2] {
		t.Fatalf("%+v", all)
	}
	from := t0.Add(30 * time.Minute)
	got, _ := s.ListJobs(JobFilter{AgentID: &a.ID, TargetID: &tid, Status: "success", Kind: "backup", From: &from, Limit: 1, Offset: 1})
	if len(got) != 1 || got[0].ID != ids[1] {
		t.Fatalf("%+v", got)
	}
}
