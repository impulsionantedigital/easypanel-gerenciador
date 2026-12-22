package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/auth"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

const (
	maxHeartbeatBody = 1 << 20
	maxLogBody       = 256 << 10
	maxDefaultBody   = 64 << 10
)

type agentAPI struct{ Deps }

type ctxKey struct{}

func agentFrom(ctx context.Context) store.Agent {
	a, _ := ctx.Value(ctxKey{}).(store.Agent)
	return a
}

func mountAgent(r chi.Router, a *agentAPI) {
	r.Use(a.authenticate)
	r.Post("/heartbeat", a.heartbeat)
	r.Get("/jobs/next", a.nextJob)
	r.Post("/jobs/{id}/start", a.startJob)
	r.Post("/jobs/{id}/log", a.logJob)
	r.Post("/jobs/{id}/finish", a.finishJob)
}

func (a *agentAPI) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		const p = "bearer "
		if len(h) <= len(p) || !strings.EqualFold(h[:len(p)], p) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		ag, err := a.Store.AgentByTokenHash(auth.HashToken(strings.TrimSpace(h[len(p):])))
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				slog.Error("agent auth lookup", "err", err)
				writeErr(w, http.StatusInternalServerError, "internal error")
				return
			}
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if ag.Revoked {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, ag)))
	})
}

// decode reads a size-limited JSON body; it writes the error response and
// returns false on failure.
func decode(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, "body too large")
		} else {
			writeErr(w, http.StatusBadRequest, "invalid json")
		}
		return false
	}
	return true
}

func storeErr(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "conflict")
	case errors.Is(err, store.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "invalid request")
	default:
		slog.Error("agent api", "op", op, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

func jobID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid job id")
		return 0, false
	}
	return id, true
}

func (a *agentAPI) heartbeat(w http.ResponseWriter, r *http.Request) {
	var hb protocol.Heartbeat
	if !decode(w, r, maxHeartbeatBody, &hb) {
		return
	}
	if hb.Connections == nil {
		hb.Connections = []protocol.Connection{}
	}
	for i := range hb.Connections {
		if hb.Connections[i].Databases == nil {
			hb.Connections[i].Databases = []string{}
		}
	}
	ag := agentFrom(r.Context())
	if err := a.Store.TouchAgentAt(ag.ID, hb.AgentVersion, hb.Connections, a.Now()); err != nil {
		storeErr(w, "touch", err)
		return
	}
	if err := a.Store.SyncTargets(ag.ID, hb.Connections); err != nil {
		storeErr(w, "sync", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *agentAPI) nextJob(w http.ResponseWriter, r *http.Request) {
	ag := agentFrom(r.Context())
	deadline := time.NewTimer(a.LongPoll)
	defer deadline.Stop()
	tick := time.NewTicker(a.PollInterval)
	defer tick.Stop()
	for {
		if r.Context().Err() != nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		j, err := a.Store.ClaimNextJob(ag.ID, a.Now())
		if err != nil {
			storeErr(w, "claim", err)
			return
		}
		if j != nil {
			writeJSON(w, http.StatusOK, protocol.Job{
				ID: j.ID, Kind: j.Kind, Connection: j.Connection, Database: j.Database,
				S3Key: j.S3Key, Meta: j.Meta, Sha256: j.Sha256,
			})
			return
		}
		select {
		case <-r.Context().Done():
			w.WriteHeader(http.StatusNoContent)
			return
		case <-deadline.C:
			w.WriteHeader(http.StatusNoContent)
			return
		case <-tick.C:
		}
	}
}

func (a *agentAPI) startJob(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	if err := a.Store.StartJob(agentFrom(r.Context()).ID, id, a.Now()); err != nil {
		storeErr(w, "start", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *agentAPI) logJob(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	var c protocol.LogChunk
	if !decode(w, r, maxLogBody, &c) {
		return
	}
	if err := a.Store.AppendLog(agentFrom(r.Context()).ID, id, c.Text, a.Now()); err != nil {
		storeErr(w, "log", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *agentAPI) finishJob(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	var f protocol.JobFinish
	if !decode(w, r, maxDefaultBody, &f) {
		return
	}
	if err := a.Store.FinishJob(agentFrom(r.Context()).ID, id, f, a.Now()); err != nil {
		storeErr(w, "finish", err)
		return
	}
	if a.OnJobFinished != nil {
		j, err := a.Store.GetJob(id)
		if err != nil {
			slog.Error("agent api: reread finished job", "job", id, "err", err)
		} else {
			if a.Hooks != nil {
				a.Hooks.Add(1) // before returning, so a shutdown Wait cannot miss it
			}
			go func() {
				if a.Hooks != nil {
					defer a.Hooks.Done()
				}
				defer func() {
					if p := recover(); p != nil {
						slog.Error("agent api: OnJobFinished panic", "job", id, "panic", p)
					}
				}()
				a.OnJobFinished(j)
			}()
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
