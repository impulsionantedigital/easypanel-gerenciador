package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
)

func TestAuthHeaderOnEveryRequest(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.WriteHeader(204)
	}))
	defer srv.Close()
	c := New(srv.URL+"/", "tok")
	ctx := context.Background()
	if err := c.Heartbeat(ctx, protocol.Heartbeat{}); err != nil {
		t.Fatal(err)
	}
	if j, err := c.NextJob(ctx); err != nil || j != nil {
		t.Fatalf("204 must give nil,nil: %v %v", j, err)
	}
	_ = c.Start(ctx, 5)
	_ = c.Log(ctx, 5, "x")
	_ = c.Finish(ctx, 5, protocol.JobFinish{Status: "success"})
	if len(seen) != 5 {
		t.Fatalf("got %v", seen)
	}
	for _, s := range seen {
		if !strings.HasSuffix(s, " Bearer tok") {
			t.Fatalf("missing auth: %s", s)
		}
	}
	if seen[2] != "POST /api/agent/jobs/5/start Bearer tok" {
		t.Fatalf("bad path: %s", seen[2])
	}
}

func TestNextJobDecodesAndErrors(t *testing.T) {
	code := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code == 200 {
			w.Write([]byte(`{"id":3,"kind":"backup","connection":"pg","database":"d","s3_key":"k"}`))
			return
		}
		w.WriteHeader(code)
		w.Write([]byte(strings.Repeat("x", 2000)))
	}))
	defer srv.Close()
	c := New(srv.URL, "t")
	j, err := c.NextJob(context.Background())
	if err != nil || j == nil || j.ID != 3 || j.Connection != "pg" {
		t.Fatalf("%+v %v", j, err)
	}
	code = 401
	if _, err := c.NextJob(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("want ErrUnauthorized, got %v", err)
	}
	code = 500
	_, err = c.NextJob(context.Background())
	if err == nil || !strings.Contains(err.Error(), "500") || len(err.Error()) > 600 {
		t.Fatalf("bad error: %v", err)
	}
}
