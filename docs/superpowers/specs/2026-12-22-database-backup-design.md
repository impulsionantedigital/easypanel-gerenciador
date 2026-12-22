# Database Backup — Design

Data: 2026-12-22
Local do código: `database-backup/` (dentro do monorepo `easypanel-gerenciador`, que vai reunir soluções diversas para Easypanel).

## 1. Intenção

O usuário mantém **vários servidores Easypanel**, cada um com bancos MySQL e PostgreSQL rodando como serviços. Quer **uma única instância central** com interface web rica para:

- configurar o backup de todos os bancos de todos os servidores;
- definir a pasta de destino no bucket S3 (um único bucket para tudo);
- ver histórico, status e logs;
- rodar backup sob demanda e **restaurar** a partir da tela.

Requisito original mantido: **credenciais dos bancos chegam por variáveis de ambiente**, e o destino é **AWS S3**.

## 2. Objetivos, não-objetivos, anti-objetivos

**Objetivos**
- Backup agendado (cron) e manual de bancos MySQL/MariaDB e PostgreSQL.
- Upload para S3 com pasta de destino configurável por banco.
- Retenção por quantidade de backups por banco.
- Histórico com status, tamanho, duração, logs; download do arquivo.
- Restore para o mesmo banco ou para outro banco (inclusive em outro servidor).
- Ver quais servidores/agentes estão online.

**Não-objetivos (por enquanto)**
- Notificações (e-mail, Slack, webhook).
- Criptografia própria dos arquivos (fica a do S3/SSE).
- Outros bancos (Mongo, Redis etc.), backup de volumes/arquivos.
- Múltiplos usuários/permissões — só um admin.
- Integração com a API do Easypanel (descoberta automática de serviços).

**Anti-objetivos (seria falha mesmo funcionando)**
- Exigir expor portas de banco na internet.
- Credenciais de banco saírem do servidor onde o banco roda (nunca trafegam para a central nem ficam salvas nela).
- Restore destrutivo sem confirmação explícita.
- Exigir que os servidores Easypanel abram portas de entrada.

## 3. Restrições

- Bancos do Easypanel ficam na rede Docker interna de cada servidor; só algo rodando **no mesmo servidor** os alcança.
- Deploy precisa ser simples no Easypanel: imagens Docker, configuração por env, volume persistente.
- Um bucket S3 compartilhado por todos.
- Bancos de até alguns GB (confirmado pelo usuário). Por isso dump plain SQL single-thread é aceitável; não é preciso restore paralelo.

## 4. Abordagens consideradas

**Conectividade com os bancos**
| Opção | Prós | Contras |
|---|---|---|
| A. Expor porta do banco, central conecta direto | uma peça só | bancos expostos na internet |
| **B. Agente leve em cada servidor + central** ✅ | bancos nunca expostos, credenciais ficam locais, escala para vários servidores | duas peças para manter |
| C. Central faz SSH nos servidores | sem agente | central guarda chaves SSH com acesso total |

**Escolhida: B** (decisão do usuário).

**Stack**
| Opção | Prós | Contras |
|---|---|---|
| **1. Go (agente e central) + React/Vite embutido + SQLite** ✅ | binário único, imagens pequenas, deploy trivial, sem banco extra | — |
| 2. Node/TS (NestJS/Next) + Postgres | ecossistema web familiar | imagens maiores, central depende de outro banco |
| 3. Python FastAPI + HTMX | rápido de fazer | UI menos rica que o pedido |

**Escolhida: 1** (decisão minha; o usuário delegou a stack).

## 5. Arquitetura

```
 Servidor Easypanel 1                Servidor Easypanel N
 ┌──────────────────────┐            ┌──────────────────────┐
 │ mysql   postgres     │            │ postgres             │
 │    ▲       ▲         │            │    ▲                 │
 │    └─ agent ─────────┼──┐      ┌──┼─ agent               │
 └──────────┬───────────┘  │      │  └──────┬───────────────┘
            │ dump/restore │      │         │
            ▼              │HTTPS │         ▼
        ┌────────┐         │(saída)       ┌────────┐
        │  S3    │◄────────┼──────┼───────│  S3    │ (mesmo bucket)
        └────────┘         ▼      ▼       └────────┘
                      ┌─────────────────┐
                      │ central (server)│  UI web + API + SQLite
                      └─────────────────┘
```

- **Agente**: só conexões de saída. Faz polling na central pedindo tarefas, executa dump/restore localmente, envia/baixa direto do S3, reporta status e logs.
- **Central**: UI, API, agendador (cron), histórico, retenção. Guarda configuração em SQLite. Nunca conecta nos bancos.

### 5.1 Estrutura do repositório

```
database-backup/
  agent/        # binário Go do agente + Dockerfile
  server/       # binário Go da central + Dockerfile
    web/        # SPA React (Vite), embutida no binário via embed
  shared/       # tipos do protocolo agente↔central (módulo Go compartilhado)
  README.md     # como subir no Easypanel
```

## 6. Agente

### 6.1 Variáveis de ambiente

```
CENTRAL_URL=https://backup.meudominio.com
AGENT_TOKEN=...            # gerado na central ao cadastrar o servidor

S3_BUCKET=meu-bucket
S3_REGION=us-east-1
AWS_ACCESS_KEY_ID=...
AWS_SECRET_ACCESS_KEY=...
S3_ENDPOINT=               # opcional (compatíveis com S3)

# Conexões de banco, indexadas
DB_1_NAME=mysql-app        # nome amigável, único no agente
DB_1_TYPE=mysql            # mysql | postgres
DB_1_HOST=meuprojeto_mysql
DB_1_PORT=3306
DB_1_USER=root
DB_1_PASSWORD=...
DB_1_DATABASES=*           # "*" = todos (exceto bancos de sistema) ou lista "app,crm"

DB_2_NAME=pg-principal
DB_2_TYPE=postgres
...
```

Bancos de sistema ignorados no `*`: MySQL `mysql, information_schema, performance_schema, sys`; Postgres `postgres, template0, template1`.

### 6.2 Comportamento

- Ao iniciar e periodicamente (ex.: a cada 60s), envia **heartbeat + inventário**: conexões (nome, tipo, versão do servidor), bancos descobertos em cada uma, versão do agente. Sem credenciais.
- Faz **long-polling** por tarefas (`backup` ou `restore`).
- Executa uma tarefa por vez por conexão (concorrência entre conexões permitida, limite configurável `MAX_CONCURRENT_JOBS`, padrão 2).
- **Backup**: dump em streaming → gzip → upload multipart para S3 (sem arquivo temporário completo em disco). Reporta tamanho, duração, chave S3 e log.
- **Restore** (decisão do usuário: **apagar e recriar**): o banco alvo vira uma cópia fiel do backup.
  1. Postgres: encerra conexões ativas no banco alvo (`pg_terminate_backend`), `DROP DATABASE IF EXISTS`, `CREATE DATABASE`. MySQL: `DROP DATABASE IF EXISTS`, `CREATE DATABASE` (charset/collation padrão do servidor).
  2. Baixa do S3 em streaming → gunzip → aplica no banco recém-criado.
  - O usuário de banco configurado no agente precisa de permissão de DROP/CREATE DATABASE (e, no Postgres, de encerrar conexões). O README deve dizer isso; usar o root/superuser do serviço do Easypanel atende.
  - Em caso de erro no meio do restore, o banco alvo fica incompleto; o job falha com log e a UI avisa.
- Logs da tarefa (stderr do dump/restore + mensagens do agente) enviados à central ao final (e em blocos durante a execução, se simples de fazer).

### 6.3 Ferramentas de dump

- **MySQL/MariaDB**: `mysqldump --single-transaction --routines --triggers --events --set-gtid-purged=OFF` (o último só quando suportado), **sem** `--databases` (o nome do banco não fica gravado no arquivo, permitindo restaurar com outro nome). Restore com `mysql <banco_alvo>`.
- **PostgreSQL**: `pg_dump` em formato plain SQL com `--no-owner --no-privileges` (sem `--clean`, já que o banco é recriado). Restore com `psql -v ON_ERROR_STOP=1 -d <banco_alvo>`.
- Formato final dos dois: `.sql.gz`.
- A imagem do agente traz o cliente PostgreSQL mais recente (compatível com servidores mais antigos) e um cliente MySQL que funcione com MySQL 5.7/8.x e MariaDB. Escolher a base da imagem e os pacotes fica com o builder; é obrigatório testar contra MySQL 8, MariaDB e Postgres 14–17.

## 7. Central

### 7.1 Variáveis de ambiente

```
ADMIN_USER=admin
ADMIN_PASSWORD=...
SESSION_SECRET=...
DATA_DIR=/data             # SQLite; montar volume no Easypanel
TZ=America/Sao_Paulo       # fuso usado pelo cron

S3_BUCKET / S3_REGION / AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY / S3_ENDPOINT
```

A central também tem credenciais do S3 para: **retenção** (apagar backups antigos), **download** (URL pré-assinada) e conferir se um arquivo existe antes de oferecer o restore.

### 7.2 Modelo de dados (SQLite)

- **agents**: id, nome, hash do token, última vez visto, versão, inventário (JSON).
- **targets** (um por banco descoberto): agente, conexão, banco, ativo, cron, pasta de destino, retenção (qtd).
- **jobs**: tipo (backup/restore), target de origem, destino do restore, status (`pending`, `running`, `success`, `failed`, `expired`), início/fim, tamanho, chave S3, log, quem disparou (agenda/manual).

### 7.3 Agendamento e retenção

- A central roda o cron; quando dispara, cria um job `pending` para o agente.
- Agente offline: o job fica pendente e expira após um tempo (padrão 1h) → `expired`, visível no histórico.
- Não enfileirar um segundo backup agendado do mesmo target se já houver um pendente/rodando.
- Job em `running` sem notícia do agente (sem log/heartbeat do job) por mais que `JOB_STALE_TIMEOUT` (padrão 2h) → `failed` com motivo "agente parou de responder".
- Após backup com sucesso: manter os N mais recentes **com sucesso** daquele target; apagar do S3 e marcar como removido no histórico os mais antigos.

### 7.3.1 Backup da própria central (aprovado pelo usuário)

- Persistência da central: SQLite em `/data` (aprovado).
- Diariamente (cron `SELF_BACKUP_CRON`, padrão `0 3 * * *`), a central gera uma cópia consistente do SQLite (`VACUUM INTO` ou backup API), compacta e envia para `_central/{AAAA-MM-DD}.db.gz` no mesmo bucket. Retenção `SELF_BACKUP_RETENTION` (padrão 14).
- README documenta como restaurar: baixar o arquivo, descompactar em `/data` e reiniciar.

### 7.4 Caminho no S3

`{pasta_destino}/{banco}/{AAAA-MM-DD_HH-mm-ss}.sql.gz`

Cada objeto é gravado com **metadados S3** (`x-amz-meta-*`): servidor, conexão, tipo de banco, banco, data, versão do servidor de banco, id do job. Assim o histórico pode ser reconstruído a partir do bucket se a central perder o `/data` (decisão minha). A tela de "importar do bucket" fica fora da v1; até lá, restore manual com `psql`/`mysql` documentado no README.

Pasta de destino padrão: `{servidor}/{conexão}` — editável por target na UI. Placeholders `{servidor}`, `{conexao}`, `{banco}` aceitos.

### 7.5 Telas

1. **Login.**
2. **Dashboard**: servidores online/offline, últimos backups, falhas recentes, próximos agendados.
3. **Servidores**: lista de agentes com status e versão. "Adicionar servidor" → gera token e mostra o bloco de env pronto para colar no Easypanel. Revogar token.
4. **Bancos**: árvore servidor → conexão → banco. Para cada banco: ativar, cron (com presets diário/a cada 6h/semanal + campo livre e prévia "próximas execuções"), pasta de destino, retenção, botão **Backup agora**. Bancos que sumiram do inventário aparecem marcados como "não encontrado".
5. **Histórico**: tabela filtrável (servidor, banco, status, tipo, período) com tamanho, duração, ver log, **baixar**, **restaurar**.
6. **Restaurar** (modal): escolhe destino (servidor → conexão → banco existente ou novo nome). Exige digitar o nome do banco alvo para confirmar. Aviso claro de que o banco alvo será **apagado e recriado**.

UI em português.

### 7.6 Protocolo agente ↔ central

HTTPS + JSON, autenticação por `Authorization: Bearer <AGENT_TOKEN>`.

- `POST /api/agent/heartbeat` — inventário.
- `GET  /api/agent/jobs/next` — long-poll (~30s), devolve no máximo um job.
- `POST /api/agent/jobs/{id}/start`
- `POST /api/agent/jobs/{id}/log` — blocos de log (também serve de sinal de vida do job; enviar pelo menos a cada 60s enquanto roda).
- `POST /api/agent/jobs/{id}/finish` — status, tamanho, chave S3, erro.

O job enviado ao agente contém só identificadores (nome da conexão, banco) e a chave S3 — nunca credenciais.

## 8. Deploy no Easypanel

- Duas imagens Docker: `database-backup-server` e `database-backup-agent`.
- Central: um app com domínio HTTPS, volume em `/data`, envs acima.
- Agente: um app em cada servidor, no mesmo projeto/rede dos bancos (ou com acesso à rede deles), envs acima, sem domínio.
- README com o passo a passo e exemplos de env.

## 9. Segurança

- Tokens de agente armazenados como hash; revogáveis.
- Login admin com sessão via cookie HttpOnly; limitar tentativas de login.
- Credenciais de banco só no env do agente.
- Restore exige confirmação digitada.

## 10. Decisões tomadas por mim (revisar)

- Stack Go + React/Vite + SQLite.
- Polling do agente (só saída), credenciais S3 no agente e na central.
- Formato `.sql.gz` para os dois bancos.
- Metadados S3 em cada objeto para reconstruir histórico; tela de importação fora da v1.
- Timeout de job travado (2h) e expiração de job pendente (1h), configuráveis.
- Retenção por quantidade.

## 11. Deixado para o builder

- Bibliotecas Go (router, SQLite driver, cron parser, AWS SDK v2), biblioteca de componentes React.
- Base da imagem do agente e versões dos clientes de banco (respeitando 6.3).
- Detalhes de UI e layout dentro das telas da seção 7.5.
- Estratégia de testes (integração com bancos reais via Docker é esperada).
