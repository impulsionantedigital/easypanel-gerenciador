// Package api is the central server's HTTP API.
package api

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/auth"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/scheduler"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

// Deps are the router dependencies.
type Deps struct {
	Store         *store.Store
	Admin         *auth.Admin // nil disables the admin API and UI
	Scheduler     *scheduler.Scheduler
	S3            ObjectPresigner
	Web           fs.FS  // built SPA; may be nil
	PublicURL     string // optional; used for CENTRAL_URL in the agent env block
	TZName        string // IANA name of the scheduling timezone, exposed by /api/me; default UTC
	Now           func() time.Time
	OnJobFinished func(store.Job) // may be nil
	Hooks         *sync.WaitGroup // optional: tracks in-flight OnJobFinished calls
	LongPoll      time.Duration   // default 30s
	PollInterval  time.Duration   // default 1s
}

func (d *Deps) defaults() {
	if d.TZName == "" {
		d.TZName = "UTC"
	}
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
	if deps.Admin != nil {
		mountUI(r, &adminAPI{Deps: deps})
	}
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
