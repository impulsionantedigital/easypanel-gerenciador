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
	c, _ := New(srv.URL+"/", "tok", false)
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
	c, _ := New(srv.URL, "t", false)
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

func TestNewValidatesURL(t *testing.T) {
	cases := []struct {
		url   string
		allow bool
		ok    bool
	}{
		{"https://central.example.com", false, true},
		{"http://central.example.com", false, false},
		{"http://central.example.com", true, true},
		{"http://localhost:8080", false, true},
		{"http://127.0.0.1:8080", false, true},
		{"http://127.5.6.7", false, true},
		{"http://[::1]:8080", false, true},
		{"ftp://central.example.com", true, false},
		{"https://", false, false},
		{"central.example.com", false, false},
		{"", false, false},
	}
	for _, c := range cases {
		_, err := New(c.url, "t", c.allow)
		if (err == nil) != c.ok {
			t.Errorf("New(%q, allow=%v): err=%v, want ok=%v", c.url, c.allow, err, c.ok)
		}
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	hit := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(204)
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusFound)
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "t", false)
	if err := c.Heartbeat(context.Background(), protocol.Heartbeat{}); err == nil {
		t.Fatal("3xx must be an error")
	}
	if _, err := c.NextJob(context.Background()); err == nil {
		t.Fatal("3xx must be an error")
	}
	if hit {
		t.Fatal("redirect was followed")
	}
}

func TestIsClientError(t *testing.T) {
	if !IsClientError(ErrUnauthorized) || !IsClientError(&StatusError{Code: 409}) {
		t.Fatal("4xx must be client errors")
	}
	if IsClientError(&StatusError{Code: 500}) || IsClientError(errors.New("net")) {
		t.Fatal("5xx/network are not client errors")
	}
}
