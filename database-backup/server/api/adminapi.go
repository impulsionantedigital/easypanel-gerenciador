package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/protocol"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/internal/s3store"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/auth"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/scheduler"
	"github.com/improvebytech/easypanel-gerenciador/database-backup/server/store"
)

// ObjectPresigner is the part of s3store.Store the admin API uses.
type ObjectPresigner interface {
	Head(ctx context.Context, key string) (map[string]string, int64, error)
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
}

const (
	onlineWindow    = 3 * time.Minute
	downloadTTL     = 15 * time.Minute
	maxAdminBody    = 64 << 10
	maxFolderTplLen = 200
)

var (
	agentNameRe   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	placeholderRe = regexp.MustCompile(`\{[^{}]*\}`)
	knownHolders  = map[string]bool{"{servidor}": true, "{conexao}": true, "{banco}": true}
	systemDBs     = map[protocol.DBType]map[string]bool{
		protocol.DBMySQL:    {"mysql": true, "information_schema": true, "performance_schema": true, "sys": true},
		protocol.DBPostgres: {"postgres": true, "template0": true, "template1": true},
	}
)

type adminAPI struct{ Deps }

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// requireJSON rejects mutating requests that are not application/json (CSRF
// defence: a cross-site form cannot send that content type).
func requireJSON(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || mt != "application/json" {
				writeErr(w, http.StatusUnsupportedMediaType, "Content-Type deve ser application/json")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (a *adminAPI) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.Admin.Valid(r) {
			writeErr(w, http.StatusUnauthorized, "não autenticado")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func mountUI(r chi.Router, a *adminAPI) {
	r.Group(func(r chi.Router) {
		r.Use(securityHeaders)
		r.Group(func(r chi.Router) {
			r.Use(requireJSON)
			r.Post("/api/login", a.login)
			r.Post("/api/logout", a.logout)
		})
		r.With(a.requireSession).Get("/api/me", a.me)
		r.Route("/api/admin", func(r chi.Router) {
			r.Use(a.requireSession, requireJSON)
			r.Get("/agents", a.listAgents)
			r.Post("/agents", a.createAgent)
			r.Post("/agents/{id}/revoke", a.revokeAgent)
			r.Get("/targets", a.listTargets)
			r.Put("/targets/{id}", a.updateTarget)
			r.Post("/targets/{id}/run", a.runTarget)
			r.Get("/jobs", a.listJobs)
			r.Get("/jobs/{id}", a.getJob)
			r.Get("/jobs/{id}/download", a.download)
			r.Post("/jobs/{id}/restore", a.restore)
			r.Get("/dashboard", a.dashboard)
		})
		r.NotFound(a.spa)
		r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			writeErr(w, http.StatusMethodNotAllowed, "método não permitido")
		})
	})
}

// spa serves static files from Web, falling back to index.html for non-API paths.
func (a *adminAPI) spa(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || a.Web == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		writeErr(w, http.StatusNotFound, "não encontrado")
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if st, err := fs.Stat(a.Web, name); err != nil || st.IsDir() {
		name = "index.html"
	}
	f, err := a.Web.Open(name)
	if err != nil && name == "index.html" && errors.Is(err, fs.ErrNotExist) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("Interface não compilada"))
		return
	}
	if err != nil {
		writeErr(w, http.StatusNotFound, "não encontrado")
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "erro interno")
		return
	}
	if name == "index.html" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if rs, ok := f.(interface {
		Read([]byte) (int, error)
		Seek(int64, int) (int64, error)
	}); ok {
		http.ServeContent(w, r, name, st.ModTime(), rs)
		return
	}
	data, err := fs.ReadFile(a.Web, name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "erro interno")
		return
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	_, _ = w.Write(data)
}

// ---- auth ----

func (a *adminAPI) login(w http.ResponseWriter, r *http.Request) {
	var raw struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if !decode(w, r, maxAdminBody, &raw) {
		return
	}
	ip := a.Admin.ClientIP(r)
	if !a.Admin.Attempt(ip) {
		writeErr(w, http.StatusTooManyRequests, "muitas tentativas; tente novamente em 15 minutos")
		return
	}
	if !a.Admin.CheckCredentials(raw.User, raw.Password) {
		slog.Warn("admin login failed", "ip", ip)
		writeErr(w, http.StatusUnauthorized, "usuário ou senha inválidos")
		return
	}
	a.Admin.ResetFailures(ip)
	a.Admin.SetSession(w, r)
	writeJSON(w, http.StatusOK, map[string]string{"user": a.Admin.User()})
}

func (a *adminAPI) logout(w http.ResponseWriter, r *http.Request) {
	a.Admin.ClearSession(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (a *adminAPI) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"user": a.Admin.User(), "tz": a.TZName})
}

// ---- helpers ----

func adminErr(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "não encontrado")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "conflito")
	case errors.Is(err, store.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "requisição inválida")
	default:
		slog.Error("admin api", "op", op, "err", err)
		writeErr(w, http.StatusInternalServerError, "erro interno")
	}
}

func idParam(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "id inválido")
		return 0, false
	}
	return id, true
}

func ts(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// ---- agents ----

type agentDTO struct {
	ID          int64                 `json:"id"`
	Name        string                `json:"name"`
	Online      bool                  `json:"online"`
	Version     string                `json:"version"`
	LastSeen    *time.Time            `json:"last_seen"`
	Revoked     bool                  `json:"revoked"`
	Connections []protocol.Connection `json:"connections"`
}

func (a *adminAPI) agentDTO(ag store.Agent) agentDTO {
	conns := ag.Inventory
	if conns == nil {
		conns = []protocol.Connection{}
	}
	return agentDTO{
		ID: ag.ID, Name: ag.Name, Version: ag.Version, LastSeen: ts(ag.LastSeen), Revoked: ag.Revoked,
		Online:      !ag.Revoked && ag.LastSeen != nil && a.Now().Sub(*ag.LastSeen) < onlineWindow,
		Connections: conns,
	}
}

func (a *adminAPI) listAgents(w http.ResponseWriter, r *http.Request) {
	ags, err := a.Store.ListAgents()
	if err != nil {
		adminErr(w, "list agents", err)
		return
	}
	out := make([]agentDTO, 0, len(ags))
	for _, ag := range ags {
		out = append(out, a.agentDTO(ag))
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *adminAPI) publicURL(r *http.Request) string {
	if a.PublicURL != "" {
		return strings.TrimRight(a.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (a *adminAPI) createAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, maxAdminBody, &in) {
		return
	}
	if !agentNameRe.MatchString(in.Name) {
		writeErr(w, http.StatusBadRequest, "nome inválido: use 1 a 64 caracteres entre letras, números, ponto, hífen e sublinhado")
		return
	}
	plain, hash := auth.NewAgentToken()
	ag, err := a.Store.CreateAgent(in.Name, hash)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeErr(w, http.StatusConflict, "já existe um agente com esse nome")
			return
		}
		adminErr(w, "create agent", err)
		return
	}
	env := fmt.Sprintf(`CENTRAL_URL=%s
AGENT_TOKEN=%s
S3_BUCKET=seu-bucket
S3_REGION=us-east-1
S3_ENDPOINT=
AWS_ACCESS_KEY_ID=sua-access-key
AWS_SECRET_ACCESS_KEY=sua-secret-key
MAX_CONCURRENT_JOBS=2
DB_1_NAME=principal
DB_1_TYPE=postgres
DB_1_HOST=postgres
DB_1_PORT=5432
DB_1_USER=backup
DB_1_PASSWORD=troque-esta-senha
DB_1_DATABASES=*
`, a.publicURL(r), plain)
	writeJSON(w, http.StatusCreated, map[string]any{"agent": a.agentDTO(ag), "token": plain, "env": env})
}

func (a *adminAPI) revokeAgent(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := a.Store.RevokeAgentAt(id, a.Now()); err != nil {
		adminErr(w, "revoke", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- targets ----

type targetDTO struct {
	ID         int64           `json:"id"`
	AgentID    int64           `json:"agent_id"`
	AgentName  string          `json:"agent_name"`
	Connection string          `json:"connection"`
	Database   string          `json:"database"`
	DBType     protocol.DBType `json:"db_type"`
	Enabled    bool            `json:"enabled"`
	Cron       string          `json:"cron"`
	FolderTpl  string          `json:"folder_tpl"`
	Retention  int             `json:"retention"`
	Missing    bool            `json:"missing"`
}

func toTargetDTO(t store.Target, agentName string) targetDTO {
	return targetDTO{ID: t.ID, AgentID: t.AgentID, AgentName: agentName, Connection: t.Connection, Database: t.Database,
		DBType: t.DBType, Enabled: t.Enabled, Cron: t.Cron, FolderTpl: t.FolderTpl, Retention: t.Retention, Missing: t.Missing}
}

func (a *adminAPI) agentNames() (map[int64]string, error) {
	ags, err := a.Store.ListAgents()
	if err != nil {
		return nil, err
	}
	m := make(map[int64]string, len(ags))
	for _, ag := range ags {
		m[ag.ID] = ag.Name
	}
	return m, nil
}

func (a *adminAPI) listTargets(w http.ResponseWriter, r *http.Request) {
	ts, err := a.Store.ListTargets()
	if err != nil {
		adminErr(w, "list targets", err)
		return
	}
	names, err := a.agentNames()
	if err != nil {
		adminErr(w, "agent names", err)
		return
	}
	out := make([]targetDTO, 0, len(ts))
	for _, t := range ts {
		out = append(out, toTargetDTO(t, names[t.AgentID]))
	}
	writeJSON(w, http.StatusOK, out)
}

func validateFolderTpl(tpl string) error {
	if len(tpl) > maxFolderTplLen {
		return fmt.Errorf("pasta de destino muito longa (máximo %d caracteres)", maxFolderTplLen)
	}
	if tpl == "" {
		return nil
	}
	if strings.HasPrefix(tpl, "/") {
		return errors.New("pasta de destino não pode ser absoluta")
	}
	if strings.ContainsAny(tpl, "\\") || strings.IndexFunc(tpl, unicode.IsControl) >= 0 {
		return errors.New("pasta de destino contém caracteres inválidos")
	}
	for _, m := range placeholderRe.FindAllString(tpl, -1) {
		if !knownHolders[m] {
			return fmt.Errorf("placeholder desconhecido %s (use {servidor}, {conexao} ou {banco})", m)
		}
	}
	if strings.ContainsAny(placeholderRe.ReplaceAllString(tpl, ""), "{}") {
		return errors.New("chaves { } inválidas na pasta de destino")
	}
	for _, seg := range strings.Split(tpl, "/") {
		if seg == ".." {
			return errors.New("pasta de destino não pode conter '..'")
		}
	}
	if strings.HasPrefix(tpl, "_central") {
		return errors.New("pasta de destino não pode começar com _central (reservado)")
	}
	return nil
}

func (a *adminAPI) updateTarget(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	var in struct {
		Enabled   bool   `json:"enabled"`
		Cron      string `json:"cron"`
		FolderTpl string `json:"folder_tpl"`
		Retention int    `json:"retention"`
	}
	if !decode(w, r, maxAdminBody, &in) {
		return
	}
	t, err := a.Store.GetTarget(id)
	if err != nil {
		adminErr(w, "get target", err)
		return
	}
	in.Cron = strings.TrimSpace(in.Cron)
	if in.Cron != "" || in.Enabled {
		if err := scheduler.ValidateCron(in.Cron); err != nil {
			writeErr(w, http.StatusBadRequest, "cron inválido: "+err.Error())
			return
		}
	}
	if in.Retention < 1 || in.Retention > 1000 {
		writeErr(w, http.StatusBadRequest, "retenção deve estar entre 1 e 1000")
		return
	}
	if err := validateFolderTpl(in.FolderTpl); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	t.Enabled, t.Cron, t.FolderTpl, t.Retention = in.Enabled, in.Cron, in.FolderTpl, in.Retention
	if err := a.Store.UpdateTarget(t); err != nil {
		adminErr(w, "update target", err)
		return
	}
	// Reload first: the change is already committed, so a failure building the response must not skip it.
	var warning string
	if err := a.Scheduler.Reload(); err != nil {
		slog.Error("admin api: scheduler reload after target update", "target", t.ID, "err", err)
		warning = "alteração salva, mas o agendador não pôde ser recarregado; reinicie o servidor"
	}
	names, err := a.agentNames()
	if err != nil {
		adminErr(w, "agent names", err)
		return
	}
	resp := struct {
		targetDTO
		Warning string `json:"warning,omitempty"`
	}{targetDTO: toTargetDTO(t, names[t.AgentID]), Warning: warning}
	writeJSON(w, http.StatusOK, resp)
}

func (a *adminAPI) runTarget(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	t, err := a.Store.GetTarget(id)
	if err != nil {
		adminErr(w, "get target", err)
		return
	}
	j, err := a.Scheduler.EnqueueBackup(t, scheduler.TriggerManual, a.Now())
	switch {
	case errors.Is(err, scheduler.ErrAlreadyRunning):
		writeErr(w, http.StatusConflict, "já existe um backup pendente ou em execução para este banco")
	case errors.Is(err, scheduler.ErrTargetUnavailable):
		writeErr(w, http.StatusConflict, "banco indisponível: ausente no inventário ou agente revogado")
	case err != nil:
		adminErr(w, "enqueue", err)
	default:
		writeJSON(w, http.StatusAccepted, toJobDTO(j, "", true))
	}
}

// ---- jobs ----

type jobDTO struct {
	ID         int64             `json:"id"`
	AgentID    int64             `json:"agent_id"`
	AgentName  string            `json:"agent_name,omitempty"`
	TargetID   *int64            `json:"target_id"`
	Kind       protocol.JobKind  `json:"kind"`
	Connection string            `json:"connection"`
	Database   string            `json:"database"`
	S3Key      string            `json:"s3_key"`
	Meta       map[string]string `json:"meta,omitempty"`
	Status     string            `json:"status"`
	Trigger    string            `json:"trigger"`
	CreatedAt  time.Time         `json:"created_at"`
	StartedAt  *time.Time        `json:"started_at"`
	FinishedAt *time.Time        `json:"finished_at"`
	SizeBytes  int64             `json:"size_bytes"`
	Sha256     string            `json:"sha256"`
	Error      string            `json:"error"`
	DeletedAt  *time.Time        `json:"deleted_at"`
	Log        *string           `json:"log,omitempty"`
}

func toJobDTO(j store.Job, agentName string, withLog bool) jobDTO {
	d := jobDTO{ID: j.ID, AgentID: j.AgentID, AgentName: agentName, TargetID: j.TargetID, Kind: j.Kind,
		Connection: j.Connection, Database: j.Database, S3Key: j.S3Key, Meta: j.Meta, Status: j.Status,
		Trigger: j.Trigger, CreatedAt: j.CreatedAt.UTC(), StartedAt: ts(j.StartedAt), FinishedAt: ts(j.FinishedAt),
		SizeBytes: j.SizeBytes, Sha256: j.Sha256, Error: j.Error, DeletedAt: ts(j.DeletedAt)}
	if withLog {
		l := j.Log
		d.Log = &l
	}
	return d
}

func (a *adminAPI) jobsDTO(jobs []store.Job) ([]jobDTO, error) {
	names, err := a.agentNames()
	if err != nil {
		return nil, err
	}
	out := make([]jobDTO, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, toJobDTO(j, names[j.AgentID], false))
	}
	return out, nil
}

func (a *adminAPI) listJobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.JobFilter{Status: q.Get("status"), Kind: q.Get("kind")}
	for name, dst := range map[string]**int64{"agent_id": &f.AgentID, "target_id": &f.TargetID} {
		if v := q.Get(name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				writeErr(w, http.StatusBadRequest, name+" inválido")
				return
			}
			*dst = &n
		}
	}
	for name, dst := range map[string]**time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				writeErr(w, http.StatusBadRequest, name+" inválido (use RFC3339)")
				return
			}
			*dst = &t
		}
	}
	for name, dst := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if v := q.Get(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				writeErr(w, http.StatusBadRequest, name+" inválido")
				return
			}
			*dst = n
		}
	}
	jobs, err := a.Store.ListJobs(f)
	if err != nil {
		adminErr(w, "list jobs", err)
		return
	}
	out, err := a.jobsDTO(jobs)
	if err != nil {
		adminErr(w, "list jobs", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *adminAPI) getJob(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	j, err := a.Store.GetJob(id)
	if err != nil {
		adminErr(w, "get job", err)
		return
	}
	names, err := a.agentNames()
	if err != nil {
		adminErr(w, "agent names", err)
		return
	}
	writeJSON(w, http.StatusOK, toJobDTO(j, names[j.AgentID], true))
}

func (a *adminAPI) download(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	j, err := a.Store.GetJob(id)
	if err != nil {
		adminErr(w, "get job", err)
		return
	}
	if j.Kind != protocol.JobBackup {
		writeErr(w, http.StatusNotFound, "este job não é um backup")
		return
	}
	if j.DeletedAt != nil {
		writeErr(w, http.StatusNotFound, "backup removido pela retenção")
		return
	}
	if j.Status != store.StatusSuccess {
		writeErr(w, http.StatusConflict, "backup não concluído com sucesso")
		return
	}
	u, err := a.S3.PresignGet(r.Context(), j.S3Key, downloadTTL)
	if err != nil {
		slog.Error("admin api: presign", "job", id, "err", err)
		writeErr(w, http.StatusBadGateway, "falha ao gerar link de download")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u, http.StatusFound)
}

func validRestoreDBName(name string, typ protocol.DBType) error {
	if name == "" || utf8.RuneCountInString(name) > 64 {
		return errors.New("nome do banco deve ter de 1 a 64 caracteres")
	}
	if name != strings.TrimSpace(name) {
		return errors.New("nome do banco não pode ter espaços no início ou no fim")
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return errors.New("nome do banco contém caracteres de controle")
	}
	if strings.HasPrefix(name, "-") {
		return errors.New("nome do banco não pode começar com '-'")
	}
	if systemDBs[typ][strings.ToLower(name)] {
		return errors.New("não é permitido restaurar sobre um banco de sistema")
	}
	return nil
}

func (a *adminAPI) restore(w http.ResponseWriter, r *http.Request) {
	id, ok := jobID(w, r)
	if !ok {
		return
	}
	var in struct {
		AgentID    int64  `json:"agent_id"`
		Connection string `json:"connection"`
		Database   string `json:"database"`
		Confirm    string `json:"confirm"`
	}
	if !decode(w, r, maxAdminBody, &in) {
		return
	}
	if in.Confirm != in.Database {
		writeErr(w, http.StatusBadRequest, "a confirmação deve ser igual ao nome do banco")
		return
	}
	src, err := a.Store.GetJob(id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "backup de origem não encontrado")
			return
		}
		adminErr(w, "get job", err)
		return
	}
	switch {
	case src.Kind != protocol.JobBackup:
		writeErr(w, http.StatusBadRequest, "o job de origem não é um backup")
		return
	case src.Status != store.StatusSuccess:
		writeErr(w, http.StatusBadRequest, "o backup de origem não foi concluído com sucesso")
		return
	case src.DeletedAt != nil:
		writeErr(w, http.StatusBadRequest, "o backup de origem foi removido")
		return
	case src.Sha256 == "":
		writeErr(w, http.StatusBadRequest, "o backup de origem não tem checksum SHA-256 registrado; restauração recusada")
		return
	case src.TargetID == nil:
		writeErr(w, http.StatusBadRequest, "o backup de origem não está associado a um banco")
		return
	}
	srcTarget, err := a.Store.GetTarget(*src.TargetID)
	if err != nil {
		adminErr(w, "get source target", err)
		return
	}
	ag, err := a.Store.GetAgent(in.AgentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "agente de destino não encontrado")
			return
		}
		adminErr(w, "get agent", err)
		return
	}
	if ag.Revoked {
		writeErr(w, http.StatusBadRequest, "o agente de destino está revogado")
		return
	}
	var conn *protocol.Connection
	for i := range ag.Inventory {
		if ag.Inventory[i].Name == in.Connection {
			conn = &ag.Inventory[i]
			break
		}
	}
	switch {
	case conn == nil:
		writeErr(w, http.StatusBadRequest, "conexão não encontrada no inventário do agente de destino")
		return
	case conn.Error != "":
		writeErr(w, http.StatusBadRequest, "a conexão de destino está com erro")
		return
	case conn.Type != srcTarget.DBType:
		writeErr(w, http.StatusBadRequest, "o tipo de banco da conexão de destino difere do backup de origem")
		return
	}
	if err := validRestoreDBName(in.Database, conn.Type); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, _, err := a.S3.Head(r.Context(), src.S3Key); err != nil {
		if errors.Is(err, s3store.ErrNotFound) {
			writeErr(w, http.StatusBadRequest, "objeto de backup não encontrado no S3")
			return
		}
		slog.Error("admin api: head", "job", id, "err", err)
		writeErr(w, http.StatusBadGateway, "falha ao verificar o backup no S3")
		return
	}
	j, err := a.Store.CreateJob(store.Job{
		Kind: protocol.JobRestore, AgentID: ag.ID, Connection: in.Connection, Database: in.Database,
		S3Key: src.S3Key, Sha256: src.Sha256, Status: store.StatusPending, Trigger: scheduler.TriggerManual, CreatedAt: a.Now(),
	})
	if err != nil {
		adminErr(w, "create restore", err)
		return
	}
	slog.Info("restore requested", "job", j.ID, "source", id, "agent", ag.ID, "connection", in.Connection)
	writeJSON(w, http.StatusCreated, toJobDTO(j, ag.Name, true))
}

// ---- dashboard ----

type upcomingDTO struct {
	TargetID   int64     `json:"target_id"`
	At         time.Time `json:"at"`
	AgentName  string    `json:"agent_name"`
	Connection string    `json:"connection"`
	Database   string    `json:"database"`
}

func (a *adminAPI) dashboard(w http.ResponseWriter, r *http.Request) {
	ags, err := a.Store.ListAgents()
	if err != nil {
		adminErr(w, "dashboard", err)
		return
	}
	names := map[int64]string{}
	online, offline := 0, 0
	for _, ag := range ags {
		names[ag.ID] = ag.Name
		if ag.Revoked {
			continue
		}
		if a.agentDTO(ag).Online {
			online++
		} else {
			offline++
		}
	}
	recent, err := a.Store.ListJobs(store.JobFilter{Limit: 10})
	if err != nil {
		adminErr(w, "dashboard", err)
		return
	}
	recentDTO := make([]jobDTO, 0, len(recent))
	for _, j := range recent {
		recentDTO = append(recentDTO, toJobDTO(j, names[j.AgentID], false))
	}
	since := a.Now().Add(-24 * time.Hour)
	failures := 0
	for off := 0; ; off += 500 {
		page, err := a.Store.ListJobs(store.JobFilter{Status: store.StatusFailed, From: &since, Limit: 500, Offset: off})
		if err != nil {
			adminErr(w, "dashboard", err)
			return
		}
		failures += len(page)
		if len(page) < 500 {
			break
		}
	}
	up := []upcomingDTO{}
	for _, u := range a.Scheduler.Upcoming(10) {
		t, err := a.Store.GetTarget(u.TargetID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			adminErr(w, "dashboard", err)
			return
		}
		up = append(up, upcomingDTO{TargetID: u.TargetID, At: u.At.UTC(), AgentName: names[t.AgentID],
			Connection: t.Connection, Database: t.Database})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"agents_online": online, "agents_offline": offline, "recent_jobs": recentDTO,
		"failures_24h": failures, "upcoming": up,
	})
}
