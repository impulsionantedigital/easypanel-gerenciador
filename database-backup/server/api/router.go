// Package api is the central server's HTTP API.
package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

// Deps are the router dependencies. Later tasks add Admin, Scheduler, S3, Web.
type Deps struct {
	Store         *store.Store
	Now           func() time.Time
	OnJobFinished func(store.Job) // may be nil
	LongPoll      time.Duration   // default 30s
	PollInterval  time.Duration   // default 1s
}

func (d *Deps) defaults() {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.LongPoll <= 0 {
		d.LongPoll = 30 * time.Second
	}
	if d.PollInterval <= 0 {
		d.PollInterval = time.Second
	}
}

// NewRouter builds the HTTP handler. Further route groups (/api/login,
// /api/admin, SPA) are mounted here by later tasks.
func NewRouter(deps Deps) http.Handler {
	deps.defaults()
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Route("/api/agent", func(r chi.Router) {
		mountAgent(r, &agentAPI{Deps: deps})
	})
	return r
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
