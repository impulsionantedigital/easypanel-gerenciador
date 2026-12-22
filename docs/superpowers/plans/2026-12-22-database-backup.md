# Database Backup Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Central web + agentes por servidor Easypanel para backup/restore de MySQL/MariaDB e PostgreSQL no S3.

**Architecture:** Um módulo Go em `database-backup/` com dois binários (`cmd/agent`, `cmd/server`). O agente faz só conexões de saída (heartbeat + long-poll), executa dump/restore com as ferramentas CLI dos bancos e lê/grava direto no S3. A central (API + agendador + SQLite + SPA React embutida) nunca toca nos bancos.

**Tech Stack:** Go 1.23+, `github.com/go-chi/chi/v5`, `modernc.org/sqlite` (sem CGO), `github.com/robfig/cron/v3`, `github.com/aws/aws-sdk-go-v2` (`service/s3`, `feature/s3/manager`), React 18 + TypeScript + Vite + Tailwind + TanStack Query + react-router. Testes de integração com Docker Compose (MinIO, MySQL 8, MariaDB 11, Postgres 14 e 17).

**Spec:** `docs/superpowers/specs/2026-12-22-database-backup-design.md`

## Global Constraints

- Todo código em `database-backup/`; módulo Go `github.com/improvebytech/easypanel-gerenciador/database-backup`.
- Credenciais de banco existem **só** no env do agente; nunca aparecem em payloads, logs enviados à central, nem no SQLite.
- Agente: apenas conexões de saída. Central: nunca conecta em bancos.
- Env do agente: `CENTRAL_URL`, `AGENT_TOKEN`, `S3_BUCKET`, `S3_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `S3_ENDPOINT` (opcional), `MAX_CONCURRENT_JOBS` (padrão 2), `DB_<n>_NAME|TYPE|HOST|PORT|USER|PASSWORD|DATABASES`.
- Env da central: `ADMIN_USER`, `ADMIN_PASSWORD`, `SESSION_SECRET`, `DATA_DIR` (padrão `/data`), `TZ`, S3 idem, `JOB_PENDING_EXPIRY` (padrão `1h`), `JOB_STALE_TIMEOUT` (padrão `2h`), `SELF_BACKUP_CRON` (padrão `0 3 * * *`), `SELF_BACKUP_RETENTION` (padrão 14), `LISTEN_ADDR` (padrão `:8080`).
- Bancos de sistema excluídos de `*`: MySQL `mysql, information_schema, performance_schema, sys`; Postgres `postgres, template0, template1`.
- Chave S3 de backup: `{pasta_destino}/{banco}/{AAAA-MM-DD_HH-mm-ss}.sql.gz`; pasta padrão `{servidor}/{conexao}`; placeholders `{servidor}`, `{conexao}`, `{banco}`. Self-backup: `_central/{AAAA-MM-DD}.db.gz`.
- Metadados S3 de cada backup: `server`, `connection`, `db-type`, `database`, `created-at` (RFC3339), `db-version`, `job-id`.
- Restore = apagar e recriar o banco alvo; exige confirmação digitada do nome (validada no servidor também).
- Dumps em streaming (sem arquivo completo em disco), gzip, `.sql.gz`.
- UI em português.

## Review Focus

1. **Nome de banco com hífen/maiúsculas/aspas** (ex.: `my-app`, `Loja`) → dump, DROP/CREATE e restore funcionam com identificadores citados. Teste em Task 4 e Task 5.
2. **Dump falha no meio** (senha errada, banco some) → upload multipart abortado, nenhum objeto fica no S3, job `failed` com stderr no log. Teste em Task 6.
3. **Agente reinicia com job em `running`** → job não é reentregue; vira `failed` ("agente parou de responder") após `JOB_STALE_TIMEOUT`. Teste em Task 10.
4. **Cron inválido digitado na UI** → API responde 400 com mensagem, nada é salvo. Teste em Task 11.
5. **Retenção** conta só backups com sucesso daquele target, nunca apaga após falha e nunca apaga o backup recém-feito. Teste em Task 10.

---

## File Structure

```
database-backup/
  go.mod
  cmd/agent/main.go                # wiring do agente
  cmd/server/main.go               # wiring da central
  internal/protocol/protocol.go    # tipos JSON agente↔central
  internal/s3store/s3store.go      # Upload/Download/Delete/Head/Presign
  internal/s3store/keys.go         # BuildBackupKey, SelfBackupKey
  agent/config/config.go           # parse do env
  agent/dbclient/dbclient.go       # interface Client + factory
  agent/dbclient/postgres.go
  agent/dbclient/mysql.go
  agent/runner/runner.go           # pipelines backup/restore
  agent/runner/logbuf.go           # buffer de log com flush periódico
  agent/client/client.go           # HTTP para a central
  agent/loop/loop.go               # heartbeat, polling, concorrência
  server/store/{store.go,migrations.go,agents.go,targets.go,jobs.go}
  server/auth/{admin.go,tokens.go}
  server/api/{router.go,agentapi.go,adminapi.go}
  server/scheduler/{scheduler.go,retention.go,selfbackup.go}
  server/web/                      # app Vite; embed.go expõe dist/
  deploy/agent.Dockerfile
  deploy/server.Dockerfile
  deploy/docker-compose.test.yml   # minio, mysql8, mariadb, pg14, pg17
  deploy/docker-compose.e2e.yml    # + server + agent
  scripts/e2e.sh
  README.md
```

---

### Task 1: Scaffold, protocolo e infraestrutura de teste

**Files:**
- Create: `database-backup/go.mod`, `internal/protocol/protocol.go`, `internal/protocol/protocol_test.go`, `deploy/docker-compose.test.yml`, `Makefile`

**Interfaces:**
- Produces (`package protocol`):
  ```go
  type DBType string // "mysql" | "postgres"
  type Connection struct { Name string; Type DBType; ServerVersion string; Databases []string; Error string }
  type Heartbeat struct { AgentVersion string; Connections []Connection }
  type JobKind string // "backup" | "restore"
  type Job struct {
      ID int64; Kind JobKind
      Connection string; Database string   // alvo onde o agente atua
      S3Key string                          // backup: destino; restore: origem
      Meta map[string]string                // backup: metadados (sem db-version; agente adiciona)
  }
  type JobFinish struct { Status string /*success|failed*/; SizeBytes int64; Error string }
  type LogChunk struct { Text string }
  ```

- [ ] **Step 1:** Teste `TestJobJSONRoundTrip`: serializa `Job{ID:7,Kind:"restore",Connection:"pg",Database:"my-app",S3Key:"a/b.sql.gz"}` e desserializa igual; campos JSON em snake_case (`s3_key`, `server_version`).
- [ ] **Step 2:** Rodar `go test ./internal/protocol/` → FAIL (pacote não existe).
- [ ] **Step 3:** Implementar tipos com tags JSON snake_case. `docker-compose.test.yml`: `minio` (9000, bucket `test` criado por `mc` init), `mysql:8` (3306), `mariadb:11` (3307), `postgres:14` (5414), `postgres:17` (5417), senha `secret` em todos. `Makefile`: `test` (unit), `test-integration` (sobe compose, `go test -tags=integration ./...`).
- [ ] **Step 4:** `go test ./internal/protocol/` → PASS; `docker compose -f deploy/docker-compose.test.yml up -d --wait` → todos healthy.
- [ ] **Step 5:** Commit `feat(database-backup): scaffold and protocol types`.

### Task 2: s3store

**Files:**
- Create: `internal/s3store/s3store.go`, `internal/s3store/keys.go`, testes `keys_test.go`, `s3store_integration_test.go` (tag `integration`)

**Interfaces:**
- Produces:
  ```go
  type Config struct { Bucket, Region, AccessKey, SecretKey, Endpoint string }
  func ConfigFromEnv() (Config, error)          // lê S3_* e AWS_*; Endpoint opcional → path-style
  func New(ctx context.Context, c Config) (*Store, error)
  func (s *Store) Upload(ctx context.Context, key string, r io.Reader, meta map[string]string) (int64, error) // multipart streaming; aborta se r retornar erro
  func (s *Store) Download(ctx context.Context, key string) (io.ReadCloser, error)
  func (s *Store) Head(ctx context.Context, key string) (meta map[string]string, size int64, err error) // ErrNotFound
  func (s *Store) Delete(ctx context.Context, key string) error
  func (s *Store) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
  var ErrNotFound error
  func BuildBackupKey(folderTpl, server, conn, db string, t time.Time) string
  func SelfBackupKey(t time.Time) string
  ```

- [ ] **Step 1:** Testes de chave:
  - `BuildBackupKey("", "srv1", "pg", "app", t)` com t=2026-12-22 03:04:05 → `"srv1/pg/app/2026-12-22_03-04-05.sql.gz"` (template vazio usa padrão `{servidor}/{conexao}`).
  - `BuildBackupKey("clientes/{banco}", "s", "c", "loja", t)` → `"clientes/loja/loja/2026-12-22_03-04-05.sql.gz"`.
  - Barras duplicadas/iniciais removidas: `"/a//b/"` → prefixo `a/b`.
  - `SelfBackupKey(t)` → `"_central/2026-12-22.db.gz"`.
- [ ] **Step 2:** `go test ./internal/s3store/` → FAIL.
- [ ] **Step 3:** Implementar. Upload com `manager.Uploader` (part size 16 MiB → teto ~160 GB, sobra para "alguns GB"); metadados via `Metadata`.
- [ ] **Step 4:** Integração contra MinIO: `TestUploadDownloadMeta` (upload 20 MiB aleatórios com meta `{"database":"app"}`, Head devolve meta e tamanho, Download igual byte a byte); `TestUploadAbortOnReaderError` (reader que falha após 17 MiB → Upload retorna erro e `Head` → `ErrNotFound`); `TestPresignGet` (GET HTTP na URL retorna 200).
- [ ] **Step 5:** `make test-integration` → PASS. Commit `feat(database-backup): s3 store`.

### Task 3: Config do agente

**Files:**
- Create: `agent/config/config.go`, `agent/config/config_test.go`

**Interfaces:**
- Produces:
  ```go
  type DBConn struct { Name string; Type protocol.DBType; Host string; Port int; User, Password string; Databases []string /* ["*"] = todos */ }
  type Config struct { CentralURL, Token string; S3 s3store.Config; MaxConcurrent int; Conns []DBConn }
  func Load(env func(string) string, environ []string) (Config, error)
  ```

- [ ] **Step 1:** Testes:
  - `DB_1_*` e `DB_3_*` (pulando o 2) → 2 conexões, ordenadas por índice.
  - `PORT` ausente → 3306 para mysql, 5432 para postgres.
  - `DATABASES` ausente → `["*"]`; `"app, crm"` → `["app","crm"]`.
  - `TYPE=mongo` → erro contendo `DB_1_TYPE`.
  - `NAME` duplicado → erro.
  - `CENTRAL_URL`/`AGENT_TOKEN` ausente → erro; `MAX_CONCURRENT_JOBS` ausente → 2.
- [ ] **Step 2:** FAIL. **Step 3:** Implementar (varre `environ` por `^DB_(\d+)_NAME=`). **Step 4:** PASS.
- [ ] **Step 5:** Commit `feat(database-backup): agent env config`.

### Task 4: dbclient Postgres

**Files:**
- Create: `agent/dbclient/dbclient.go`, `agent/dbclient/postgres.go`, `agent/dbclient/postgres_integration_test.go`

**Interfaces:**
- Produces:
  ```go
  type Client interface {
      Version(ctx context.Context) (string, error)
      ListDatabases(ctx context.Context) ([]string, error)       // sem bancos de sistema, ordenado
      Dump(ctx context.Context, db string, w io.Writer, stderr io.Writer) error
      Recreate(ctx context.Context, db string) error             // termina conexões, DROP IF EXISTS, CREATE
      Restore(ctx context.Context, db string, r io.Reader, stderr io.Writer) error
  }
  func New(c config.DBConn) (Client, error)
  ```
- Senha via env do processo filho (`PGPASSWORD`), nunca na linha de comando. Queries (Version/List/Recreate) via `psql -At -c` para evitar driver extra. Identificadores citados com aspas duplas (escapando `"`).
- Dump: `pg_dump --no-owner --no-privileges -h -p -U -d <db>`. Restore: `psql -v ON_ERROR_STOP=1 -d <db>`. Recreate conecta em `postgres`, roda `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=$1 AND pid<>pg_backend_pid()` e DROP/CREATE.

- [ ] **Step 1:** Teste de integração tabelado para pg14 e pg17, `TestPostgresRoundTrip`: cria banco `my-app` com tabela `t(id int)` + 3 linhas e uma função; Dump → buffer; adiciona tabela `extra` no original; Recreate + Restore do buffer; assert 3 linhas em `t`, função existe e tabela `extra` **não** existe.
- [ ] **Step 2:** `TestPostgresRecreateWithActiveConnection`: abre sessão `psql` ociosa no banco e `Recreate` funciona mesmo assim.
- [ ] **Step 3:** `TestPostgresListDatabases`: contém `my-app`, não contém `postgres`/`template0`/`template1`. `TestPostgresDumpBadPassword`: erro e stderr contém `authentication`.
- [ ] **Step 4:** FAIL → implementar → `make test-integration` PASS.
- [ ] **Step 5:** Commit `feat(database-backup): postgres client`.

### Task 5: dbclient MySQL/MariaDB

**Files:**
- Create: `agent/dbclient/mysql.go`, `agent/dbclient/mysql_integration_test.go`

**Interfaces:**
- Consumes: `Client` da Task 4. `New` despacha por `Type`.
- Senha via `MYSQL_PWD`. Identificadores citados com crase.
- Dump: `mysqldump --single-transaction --routines --triggers --events [--set-gtid-purged=OFF quando suportado] <db>` (sem `--databases`). Detectar suporte a `--set-gtid-purged` uma vez via `mysqldump --help`. Recreate: `DROP DATABASE IF EXISTS`, `CREATE DATABASE`. Restore: `mysql <db>`.
- Cliente: tem que funcionar contra MySQL 8 e MariaDB 11. A base da imagem fica com o implementador (Task 13), mas estes testes rodam com os mesmos binários da imagem (rodar os testes dentro do container do agente se os binários locais forem diferentes).

- [ ] **Step 1:** Integração tabelada mysql8 e mariadb, `TestMySQLRoundTrip`: banco `my-app`, tabela + trigger + procedure; dump; tabela `extra` adicionada; Recreate + Restore; asserts equivalentes à Task 4 (trigger e procedure presentes, `extra` ausente). Também restaurar com outro nome (`my-app-copy`) e conferir dados.
- [ ] **Step 2:** `TestMySQLListDatabases` exclui `mysql, information_schema, performance_schema, sys`.
- [ ] **Step 3:** FAIL → implementar → PASS.
- [ ] **Step 4:** Commit `feat(database-backup): mysql client`.

### Task 6: Runner do agente

**Files:**
- Create: `agent/runner/runner.go`, `agent/runner/logbuf.go`, `agent/runner/runner_test.go` (com fake `Client` + MinIO, tag `integration`), `agent/runner/logbuf_test.go`

**Interfaces:**
- Consumes: `dbclient.Client`, `*s3store.Store`, `protocol.Job`.
- Produces:
  ```go
  type LogSink func(ctx context.Context, text string) error
  type Runner struct { Clients map[string]dbclient.Client; Store *s3store.Store }
  func (r *Runner) Run(ctx context.Context, job protocol.Job, log LogSink) protocol.JobFinish
  func NewLogBuffer(sink LogSink, every time.Duration) *LogBuffer // io.Writer; Flush()/Close()
  ```
- Backup: `Dump` → `gzip.Writer` → `io.Pipe` → `Store.Upload(job.S3Key, meta = job.Meta + {"db-version": Version()})`. Erro de dump → `pw.CloseWithError` → upload aborta. Restore: `Head` (ErrNotFound → falha "arquivo não encontrado no S3") → `Recreate` → `Download` → `gzip.Reader` → `Restore`.
- LogBuffer envia a cada `every` (o loop usa 30s; garante o "≥ a cada 60s" do protocolo) **mesmo sem texto novo** (envia `""` como sinal de vida), e no Close.

- [ ] **Step 1:** `TestBackupSuccess`: fake dump escreve `"SELECT 1;\n"`; objeto existe, gunzip igual, meta inclui `db-version` e `database`; `JobFinish{Status:"success", SizeBytes>0}`.
- [ ] **Step 2:** `TestBackupDumpFailsMidway` (Review Focus 2): fake escreve 1 MiB e retorna erro `"boom"` com stderr `"access denied"` → `Status:"failed"`, `Error` contém `boom`, log contém `access denied`, `Head` → `ErrNotFound`.
- [ ] **Step 3:** `TestRestoreMissingObject` → failed, `Recreate` **não** chamado. `TestRestoreSuccess` → `Recreate` chamado antes de `Restore` e Restore recebe o conteúdo descompactado.
- [ ] **Step 4:** `TestLogBufferHeartbeat`: `every=10ms`, sem escrita, em 35ms o sink foi chamado ≥3 vezes.
- [ ] **Step 5:** FAIL → implementar → PASS. Commit `feat(database-backup): agent job runner`.

### Task 7: Cliente HTTP e loop do agente

**Files:**
- Create: `agent/client/client.go`, `agent/loop/loop.go`, testes com `httptest`, `cmd/agent/main.go`

**Interfaces:**
- Consumes: protocolo; endpoints da Task 9.
- Produces:
  ```go
  func client.New(baseURL, token string) *Client
  func (c *Client) Heartbeat(ctx, protocol.Heartbeat) error
  func (c *Client) NextJob(ctx) (*protocol.Job, error)   // nil em 204; timeout HTTP 40s
  func (c *Client) Start(ctx, id int64) error
  func (c *Client) Log(ctx, id int64, text string) error
  func (c *Client) Finish(ctx, id int64, f protocol.JobFinish) error
  func loop.Run(ctx context.Context, cfg config.Config, c *client.Client, r *runner.Runner, clients map[string]dbclient.Client) error
  ```
- Heartbeat no início e a cada 60s; inventário monta `Connection` por conexão (erro de conexão vai em `Connection.Error`, não derruba o agente). Bancos: `ListDatabases` filtrado pela lista `DATABASES` se não for `*`.
- Polling: só pede job se houver vaga (`MaxConcurrent`). Jobs de uma conexão que já está ocupada esperam numa fila local por conexão. Erro de rede → backoff exponencial até 30s. 401 → loga "token inválido" e tenta de novo em 60s.
- `main.go`: lê config, cria clients, store e runner, trata SIGTERM (cancela o contexto; jobs em andamento recebem `Finish failed "agente encerrado"`).

- [ ] **Step 1:** `TestHeartbeatHasNoSecrets`: fake server captura o body; não contém a senha configurada; contém nome da conexão e bancos.
- [ ] **Step 2:** `TestOneJobPerConnection`: servidor entrega 2 jobs da mesma conexão; o segundo só começa (Start) depois do Finish do primeiro. `TestConcurrencyLimit`: `MaxConcurrent=2`, 3 conexões → no máximo 2 Starts sem Finish.
- [ ] **Step 3:** `TestAuthHeader`: toda requisição tem `Authorization: Bearer <token>`.
- [ ] **Step 4:** FAIL → implementar → PASS. `go build ./cmd/agent`.
- [ ] **Step 5:** Commit `feat(database-backup): agent loop`.

### Task 8: Store da central (SQLite)

**Files:**
- Create: `server/store/*.go`, `server/store/store_test.go`

**Interfaces:**
- Produces:
  ```go
  func Open(path string) (*Store, error)   // WAL, busy_timeout 5000, migrações idempotentes
  // agents
  type Agent struct { ID int64; Name string; TokenHash []byte; LastSeen *time.Time; Version string; Inventory []protocol.Connection; Revoked bool }
  CreateAgent(name string, tokenHash []byte) (Agent, error); AgentByTokenHash([]byte) (Agent, error); ListAgents(); RevokeAgent(id); TouchAgent(id, version, inv)
  // targets
  type Target struct { ID, AgentID int64; Connection, Database string; DBType protocol.DBType; Enabled bool; Cron, FolderTpl string; Retention int; Missing bool }
  SyncTargets(agentID int64, inv []protocol.Connection) error   // cria novos (Enabled=false, Retention=7, Cron="0 2 * * *"), marca/desmarca Missing
  ListTargets(); GetTarget(id); UpdateTarget(Target) error
  // jobs
  type Job struct { ID, AgentID int64; TargetID *int64; Kind protocol.JobKind; Connection, Database, S3Key string; Meta map[string]string; Status string; Trigger string /*schedule|manual*/; CreatedAt time.Time; StartedAt, FinishedAt, LastActivity *time.Time; SizeBytes int64; Log, Error string; DeletedAt *time.Time }
  CreateJob(Job) (Job, error); ClaimNextJob(agentID int64, now time.Time) (*Job, error) // pending→running atômico
  AppendLog(id int64, text string, now time.Time) error; FinishJob(id, protocol.JobFinish, now) error
  ListJobs(JobFilter) ([]Job, error); GetJob(id); HasActiveBackup(targetID) (bool, error)
  ExpirePending(olderThan time.Time) (int, error); FailStale(inactiveSince time.Time) (int, error)
  SuccessfulBackups(targetID int64) ([]Job, error) // mais novos primeiro, DeletedAt nulo
  MarkDeleted(id int64, now time.Time) error
  ```
- `JobFilter{AgentID, TargetID *int64; Status, Kind string; From, To *time.Time; Limit, Offset int}`.

- [ ] **Step 1:** Testes:
  - `TestSyncTargetsMarksMissing`: inventário com `app,crm`, depois só `app` → `crm.Missing=true`; volta → `false`, sem duplicar.
  - `TestClaimNextJobAtomic`: 2 goroutines disputam 1 job → só uma recebe.
  - `TestExpireAndStale`: pending antigo → `expired`; running com `LastActivity` antiga → `failed` com Error `agente parou de responder`; running recente intocado.
  - `TestAppendLogUpdatesActivity`.
- [ ] **Step 2:** FAIL → implementar → PASS. Commit `feat(database-backup): server sqlite store`.

### Task 9: API dos agentes

**Files:**
- Create: `server/auth/tokens.go`, `server/api/router.go`, `server/api/agentapi.go`, `server/api/agentapi_test.go`

**Interfaces:**
- Consumes: Store (Task 8), protocolo.
- Produces:
  ```go
  func auth.NewAgentToken() (plain string, hash []byte) // 32 bytes aleatórios, base64url; hash = sha256
  func auth.HashToken(plain string) []byte
  func api.NewRouter(deps api.Deps) http.Handler
  type Deps struct { Store *store.Store; S3 *s3store.Store; Admin *auth.Admin; Now func() time.Time; OnJobFinished func(store.Job); Web fs.FS }
  ```
- Rotas: `POST /api/agent/heartbeat` (TouchAgent + SyncTargets), `GET /api/agent/jobs/next` (long-poll 30s, verificando a cada 1s ou com notificação por canal; 204 sem job), `POST /api/agent/jobs/{id}/start|log|finish`. O job tem que pertencer ao agente (senão 404). `finish` chama `OnJobFinished` (retenção). Token revogado/inválido → 401.

- [ ] **Step 1:** `TestAgentAuth`: sem token / token revogado → 401. `TestJobOwnership`: agente B não consegue `finish` em job do agente A → 404. `TestNextJobLongPoll`: com `Now` falso e timeout reduzido para teste, sem job → 204; job criado durante a espera → 200 com o job e status `running`. `TestRunningJobNotRedelivered` (parte de Review Focus 3): após claim, novo `next` → 204.
- [ ] **Step 2:** FAIL → implementar → PASS. Commit `feat(database-backup): agent api`.

### Task 10: Agendador, retenção e self-backup

**Files:**
- Create: `server/scheduler/scheduler.go`, `retention.go`, `selfbackup.go` e testes

**Interfaces:**
- Consumes: Store, `s3store` (interface mínima `Deleter{Delete}` / `Uploader{Upload}` para fakes), `BuildBackupKey`.
- Produces:
  ```go
  func New(st *store.Store, s3 ObjectStore, loc *time.Location, cfg Config) *Scheduler
  type Config struct { PendingExpiry, StaleTimeout time.Duration; SelfBackupCron string; SelfBackupRetention int; DBPath string }
  func (s *Scheduler) Start(ctx context.Context)   // cron com robfig/cron/v3 em loc; reload quando targets mudam
  func (s *Scheduler) Reload() error
  func (s *Scheduler) EnqueueBackup(t store.Target, trigger string, now time.Time) (store.Job, error) // usado por cron e "backup agora"
  func (s *Scheduler) Sweep(now time.Time)          // a cada minuto: ExpirePending, FailStale
  func (s *Scheduler) ApplyRetention(ctx context.Context, j store.Job) error // chamado via OnJobFinished
  func (s *Scheduler) SelfBackup(ctx context.Context, now time.Time) error
  func ValidateCron(expr string) error
  ```
- `EnqueueBackup` monta a chave (`BuildBackupKey(t.FolderTpl, agent.Name, t.Connection, t.Database, now.In(loc))`) e os Meta (`server, connection, db-type, database, created-at, job-id`; o `job-id` é preenchido após o insert, atualizando o Meta). Agendamento pula se `HasActiveBackup`; manual devolve erro `ErrAlreadyRunning` (a API responde 409).
- SelfBackup: `VACUUM INTO` num arquivo temporário → gzip → `Upload(SelfBackupKey(now))`; apaga `_central/` além de `SelfBackupRetention` (lista com `ListPrefix`, que precisa ser acrescentado ao s3store: `ListPrefix(ctx, prefix) ([]Object{Key, LastModified}, error)`).

- [ ] **Step 1:** `TestScheduledSkipsWhenActive`: job pending existe → cron não cria outro. `TestKeyAndMeta`: chave com fuso `America/Sao_Paulo` e meta completo.
- [ ] **Step 2:** Review Focus 5, `TestRetention`: retenção 2, 3 sucessos + 1 falha → apaga só o sucesso mais antigo (Delete + MarkDeleted); `ApplyRetention` chamado com job falho → nada apagado; o job recém-finalizado nunca é apagado.
- [ ] **Step 3:** Review Focus 3, `TestStaleRunningFails`: running com LastActivity há 2h01 → `failed`; há 1h59 → segue `running`. `TestPendingExpires`: 1h01 → `expired`.
- [ ] **Step 4:** `TestSelfBackup` (MinIO, integração): objeto `_central/2026-12-22.db.gz` descompacta em SQLite válido com as tabelas; com retenção 2 e 3 objetos antigos, sobram 2.
- [ ] **Step 5:** `TestValidateCron`: `"0 2 * * *"` ok, `"bad"` erro.
- [ ] **Step 6:** FAIL → implementar → PASS. Commit `feat(database-backup): scheduler, retention, self-backup`.

### Task 11: API admin e autenticação

**Files:**
- Create: `server/auth/admin.go`, `server/api/adminapi.go`, `server/api/adminapi_test.go`, `cmd/server/main.go`

**Interfaces:**
- Consumes: Store, Scheduler, s3store, tokens.
- Produces (JSON, todas sob `/api/admin`, exceto o login exigem cookie de sessão):
  - `POST /api/login {user,password}` → cookie `session` HttpOnly, SameSite=Lax, Secure quando a requisição veio por HTTPS (X-Forwarded-Proto), assinado com HMAC(`SESSION_SECRET`), validade 7 dias. Comparação em tempo constante. Limite: 5 falhas por IP a cada 15 min → 429. `POST /api/logout`, `GET /api/me`.
  - `GET /agents` (com `online = LastSeen < 3min`), `POST /agents {name}` → `{agent, token, env}`, onde `env` é o bloco de texto pronto para colar com `CENTRAL_URL` (derivado do Host da requisição), `AGENT_TOKEN`, placeholders S3 e um `DB_1_*` de exemplo. O token aparece só nessa resposta. `POST /agents/{id}/revoke`.
  - `GET /targets`, `PUT /targets/{id} {enabled,cron,folder_tpl,retention}` → valida cron (400 `{"error":"cron inválido: ..."}`), retenção ≥1, template só com placeholders conhecidos; chama `Scheduler.Reload`. `POST /targets/{id}/run` → 202 job / 409.
  - `GET /jobs?…` (JobFilter), `GET /jobs/{id}` (com log), `GET /jobs/{id}/download` → 302 para presign (TTL 15min).
  - `POST /jobs/{id}/restore {agent_id, connection, database, confirm}` → exige `confirm == database` (400 caso contrário), job de origem `success` e não deletado, conexão existente no inventário do agente alvo, `Head` no S3 ok. Cria job `restore` para o agente alvo.
  - `GET /dashboard` → contagem online/offline, últimos 10 jobs, falhas nas últimas 24h, próximos 10 agendados.
- `main.go`: lê env, abre store em `DATA_DIR/backup.db`, cria s3store, scheduler e router, serve a SPA (fallback para `index.html`), shutdown gracioso.

- [ ] **Step 1:** `TestLoginRateLimit`: 5 senhas erradas → a 6ª requisição dá 429, mesmo com a senha certa. `TestAdminRequiresSession` → 401.
- [ ] **Step 2:** Review Focus 4, `TestUpdateTargetInvalidCron`: 400 com `cron inválido` e target inalterado no store.
- [ ] **Step 3:** `TestCreateAgentReturnsTokenOnce`: `POST` devolve token e env contendo `AGENT_TOKEN=`; `GET /agents` não expõe token nem hash.
- [ ] **Step 4:** `TestRestoreValidation`: `confirm` diferente → 400; job de origem com falha → 400; conexão inexistente → 400; tudo certo → 201 e job pendente para o agente alvo com `S3Key` da origem.
- [ ] **Step 5:** FAIL → implementar → PASS. `go build ./cmd/server`. Commit `feat(database-backup): admin api and auth`.

### Task 12: Interface web

**Files:**
- Create: `server/web/` (Vite + React + TS + Tailwind), `server/web/embed.go` (`//go:embed dist`), testes Vitest em `server/web/src/**/*.test.tsx`

**Interfaces:**
- Consumes: API da Task 11 (tipos TS espelhando o JSON).
- Telas (spec 7.5), todas em português:
  1. `/login`.
  2. `/` Dashboard: cards de servidores online/offline, falhas 24h, tabela de últimos jobs, próximos agendados.
  3. `/servidores`: tabela (nome, online, versão, visto por último, nº de conexões); modal "Adicionar servidor" mostra o bloco env com botão copiar e o aviso "o token não será exibido novamente"; revogar com confirmação.
  4. `/bancos`: árvore servidor → conexão (tipo e versão; erro de conexão em vermelho) → banco. Linha do banco: switch ativo, cron (presets "Diário 02:00", "A cada 6h", "Semanal dom 03:00", "Personalizado"), prévia das próximas 3 execuções (calculada no cliente com `cron-parser`), pasta de destino com prévia da chave resultante, retenção, "Backup agora". Badge "não encontrado" se `missing`.
  5. `/historico`: filtros (servidor, banco, status, tipo, período), paginação, colunas data/servidor/banco/tipo/status/tamanho/duração; ações ver log (drawer, com polling de 3s enquanto `running`), baixar, restaurar.
  6. Modal Restaurar: seletor servidor → conexão (do mesmo tipo de banco) → banco existente ou novo nome; aviso "O banco **X** será apagado e recriado"; campo de confirmação; botão habilitado só quando o texto digitado bate com o nome do banco.
- Tratamento de 401 global → redireciona ao `/login`.

- [ ] **Step 1:** Vitest: `RestoreModal` com botão desabilitado até digitar exatamente o nome do banco; mostra só conexões do mesmo `db_type`. `CronField`: preset "A cada 6h" → `"0 */6 * * *"`; expressão inválida mostra erro e não chama `onChange`. `keyPreview("clientes/{banco}","s","c","loja")` → `"clientes/loja/loja/<timestamp>.sql.gz"`.
- [ ] **Step 2:** FAIL → implementar → `npm test` e `npm run build` PASS; `go build ./cmd/server` embute `dist`.
- [ ] **Step 3:** Commit `feat(database-backup): web ui`.

### Task 13: Imagens Docker, README e E2E

**Files:**
- Create: `deploy/agent.Dockerfile`, `deploy/server.Dockerfile`, `deploy/docker-compose.e2e.yml`, `scripts/e2e.sh`, `README.md`

**Interfaces:**
- Consumes: tudo.
- `server.Dockerfile`: estágio node (build web) → estágio Go (`CGO_ENABLED=0`) → `gcr.io/distroless/static` ou alpine; `VOLUME /data`; `EXPOSE 8080`.
- `agent.Dockerfile`: estágio Go → base com `pg_dump`/`psql` 17 e cliente MySQL compatível com MySQL 8 e MariaDB (sugestão: `debian:bookworm-slim` + repositório PGDG `postgresql-client-17` + `default-mysql-client`/`mariadb-client`; validar com os testes da Task 5 rodando dentro da imagem). Usuário não-root.
- `e2e.sh`: sobe compose (minio, pg17, mysql8, server, agent), loga na API, cria agente, reinicia o agente com o token, espera o inventário, ativa um target, `run`, espera `success`, insere uma linha extra no banco, restaura, confere que a linha extra sumiu e os dados originais voltaram. Faz o mesmo para MySQL.
- README (pt-BR): visão geral com o diagrama da spec, deploy da central no Easypanel (app, domínio, volume `/data`, envs), deploy do agente por servidor (mesma rede dos bancos, envs, exemplo de `DB_n_*` usando o host interno do Easypanel), permissões necessárias (DROP/CREATE DATABASE; no Postgres, superuser ou permissão para `pg_terminate_backend`), restore manual de um backup (`aws s3 cp` + `gunzip | psql`/`mysql`), restaurar a central a partir de `_central/`.

- [ ] **Step 1:** `docker build` das duas imagens OK; `docker run agent pg_dump --version` mostra 17.x.
- [ ] **Step 2:** Rodar os testes de integração da Task 5 dentro da imagem do agente → PASS.
- [ ] **Step 3:** `scripts/e2e.sh` → termina com `E2E OK` para postgres e mysql.
- [ ] **Step 4:** Commit `feat(database-backup): docker images, e2e and README`.
