# Database Backup

Gerenciador de backups de bancos MySQL/MariaDB e PostgreSQL para vários servidores Easypanel, com interface web, agendamento, retenção e restauração. Os backups vão para um único bucket S3.

São duas peças:

- **Central (mestre)** (`database-backup-central`): interface web, API, agendador (cron), histórico, retenção. Guarda a configuração num **PostgreSQL externo** (`DATABASE_URL`), então o container da central não tem estado e pode ser recriado à vontade. Nunca conecta nos bancos que são copiados.
- **Agente** (`database-backup-agent`): um por servidor Easypanel. Só faz conexões de saída (polling na central). Executa dump/restore localmente e envia/baixa direto do S3.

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
                      │ central (server)│  UI web + API
                      └────────┬────────┘
                               ▼
                      ┌─────────────────┐
                      │ PostgreSQL      │  configuração e histórico
                      └─────────────────┘
```

As credenciais dos bancos existem somente nas variáveis de ambiente do agente: nunca vão para a central, para o banco dela nem para os logs enviados.

## Imagens

O Easypanel compila as imagens direto do repositório. São dois Dockerfiles, ambos com contexto de build no diretório `database-backup/`:

| Serviço | Dockerfile |
|---|---|
| Mestre (central) | `deploy/server.Dockerfile` |
| Agente | `deploy/agent.Dockerfile` |

- A imagem do mestre é `distroless/static:nonroot` (uid 65532) e expõe `8080`. Não precisa de volume: todo o estado fica no PostgreSQL. O banco de fusos horários vai embutido no binário, então `TZ=America/Sao_Paulo` funciona.
- A imagem do agente é `debian:bookworm-slim` com `postgresql-client-18` (PGDG), `mariadb-client`, `ca-certificates` e `tzdata`, rodando como usuário `agent` (uid 10001). Restaurações usam `/tmp` para o arquivo temporário (veja "Integridade").

Modelos de variáveis para colar na aba **Ambiente**: [`deploy/central.env.example`](deploy/central.env.example) e [`deploy/agent.env.example`](deploy/agent.env.example).

### Fonte GitHub no Easypanel

Nos dois serviços (mestre e agentes), use:

- **Fonte**: GitHub, este repositório, branch `main`. Repositório privado exige o token do GitHub configurado nas configurações do Easypanel.
- **Caminho de build** (Build Path): `/database-backup`
- **Build**: Dockerfile, arquivo `deploy/server.Dockerfile` (mestre) ou `deploy/agent.Dockerfile` (agente).

Se o Easypanel não encontrar o Dockerfile, informe o caminho a partir da raiz do repositório: `database-backup/deploy/server.Dockerfile` ou `database-backup/deploy/agent.Dockerfile`.

Para atualizar, faça push na `main` e clique em **Implantar** (ou ative o deploy automático do serviço).

## Deploy do mestre no Easypanel

1. No mesmo projeto, crie um serviço **Postgres** (versão 13 ou superior) para a central. O Easypanel cuida do volume dele. Copie a **URL de conexão interna** (`postgres://usuario:senha@<projeto>_<serviço>:5432/banco`).
2. Crie um serviço **App** com a fonte GitHub e o Dockerfile `deploy/server.Dockerfile` (veja acima). Não precisa de montagem/volume.
3. Em **Domínios**, configure um domínio com HTTPS apontando para a porta `8080`.
4. Em **Ambiente**, cole o conteúdo de [`deploy/central.env.example`](deploy/central.env.example) e preencha: `DATABASE_URL` com a URL do passo 1 (acrescente `?sslmode=disable` na rede interna do Easypanel) e `SESSION_SECRET` gerado com `openssl rand -hex 32`.
5. Implante e acesse o domínio com `ADMIN_USER` / `ADMIN_PASSWORD`. As tabelas são criadas na primeira subida.

O usuário de `DATABASE_URL` precisa poder criar tabelas no banco (o dono do banco atende). Se o Postgres ainda estiver subindo, a central espera até 60 s antes de desistir.

### Variáveis da central

| Variável | Padrão | Descrição |
|---|---|---|
| `DATABASE_URL` | (obrigatória) | URL do PostgreSQL da central, ex.: `postgres://postgres:senha@meuprojeto_central-db:5432/postgres?sslmode=disable`. |
| `ADMIN_USER` | (obrigatória) | Usuário do administrador único. |
| `ADMIN_PASSWORD` | (obrigatória) | Senha, mínimo 12 caracteres. |
| `SESSION_SECRET` | (obrigatória) | Segredo de assinatura das sessões, mínimo 32 caracteres. |
| `S3_BUCKET` | (obrigatória) | Bucket compartilhado por todos os agentes. |
| `S3_REGION` | (obrigatória) | Região do bucket. |
| `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` | (obrigatórias) | Credenciais S3 (retenção, download, verificação). |
| `S3_ENDPOINT` | vazio | Endpoint para S3 compatível (MinIO etc.; usa path-style). |
| `TZ` | `UTC` | Nome IANA (ex.: `America/Sao_Paulo`); fuso usado pelo cron e pela interface. |
| `PUBLIC_URL` | vazio | URL pública usada no bloco de env do agente; sem ela é deduzida da requisição. |
| `LISTEN_ADDR` | `:8080` | Endereço de escuta. |
| `TRUST_PROXY` | `true` | Veja "Segurança". |
| `JOB_PENDING_EXPIRY` | `1h` | Job pendente cujo agente está offline (sem heartbeat há mais de 3 min) vira `expired` depois disso; jobs aguardando a vez atrás de outro job da mesma conexão, com o agente online, nunca expiram. |
| `JOB_STALE_TIMEOUT` | `2h` | Job `running` sem sinal de vida vira `failed` ("agente parou de responder"). |

## Deploy do agente (um por servidor)

1. Na central, abra **Servidores > Adicionar servidor**, dê um nome único e copie o bloco de env gerado (o token só aparece uma vez).
2. No Easypanel do servidor, crie um serviço **App** com a fonte GitHub e o Dockerfile `deploy/agent.Dockerfile` (veja "Fonte GitHub no Easypanel"), **sem domínio e sem portas**, no **mesmo projeto/rede dos bancos** (ou com acesso à rede deles).
3. Em **Ambiente**, cole o bloco gerado pelo mestre, complete com as conexões (modelo em [`deploy/agent.env.example`](deploy/agent.env.example)) e implante. Em poucos segundos o servidor aparece online no mestre. Exemplo, usando o host interno do Easypanel (`<projeto>_<serviço>`):

```
CENTRAL_URL=https://backup.meudominio.com
AGENT_TOKEN=...
S3_BUCKET=meu-bucket
S3_REGION=us-east-1
AWS_ACCESS_KEY_ID=...
AWS_SECRET_ACCESS_KEY=...

DB_1_NAME=mysql-app
DB_1_TYPE=mysql
DB_1_HOST=meuprojeto_mysql
DB_1_PORT=3306
DB_1_USER=root
DB_1_PASSWORD=...
DB_1_DATABASES=*

DB_2_NAME=pg-principal
DB_2_TYPE=postgres
DB_2_HOST=meuprojeto_postgres
DB_2_USER=postgres
DB_2_PASSWORD=...
DB_2_DATABASES=app,crm
```

### Variáveis do agente

| Variável | Padrão | Descrição |
|---|---|---|
| `CENTRAL_URL` | (obrigatória) | URL da central. Deve ser `https://`, exceto loopback ou com `ALLOW_INSECURE_CENTRAL=true`. Redirecionamentos não são seguidos. |
| `AGENT_TOKEN` | (obrigatória) | Token gerado na central. |
| `ALLOW_INSECURE_CENTRAL` | `false` | `true` permite `http://` para hosts não-loopback (rede interna confiável apenas; o token trafega em claro). |
| `S3_BUCKET`, `S3_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | (obrigatórias) | Mesmo bucket da central. |
| `S3_ENDPOINT` | vazio | S3 compatível. |
| `MAX_CONCURRENT_JOBS` | `2` | Jobs simultâneos (no máximo um por conexão). |
| `DB_<n>_NAME` | (obrigatória) | Nome amigável, único no agente. |
| `DB_<n>_TYPE` | (obrigatória) | `mysql` (inclui MariaDB) ou `postgres`. |
| `DB_<n>_HOST` | (obrigatória) | Host do banco. |
| `DB_<n>_PORT` | 3306 / 5432 | Porta. |
| `DB_<n>_USER` / `DB_<n>_PASSWORD` | usuário obrigatório | Credenciais. |
| `DB_<n>_DATABASES` | todos | `*` (todos, exceto bancos de sistema) ou lista `app,crm`. |

`DB_<n>_DATABASES` é uma **lista de permissão aplicada pelo próprio agente**: jobs (backup ou restore) em bancos fora dela, ou em bancos de sistema, são recusados mesmo que a central peça. Bancos de sistema ignorados: MySQL `mysql, information_schema, performance_schema, sys`; Postgres `postgres, template0, template1`.

### Permissões necessárias

O restore **apaga e recria** o banco alvo. O usuário configurado precisa poder:

- **MySQL/MariaDB**: `DROP`/`CREATE` em bancos, além de leitura para o dump (`SELECT`, `LOCK TABLES`, `SHOW VIEW`, `TRIGGER`, `EVENT`, `PROCESS` conforme o conteúdo). O root do serviço atende.
- **PostgreSQL** (servidor 13 ou superior): `CREATEDB`, ser dono do banco (ou superuser) e poder encerrar conexões ativas (`pg_terminate_backend`: superuser, ou membro de `pg_signal_backend`). O restore bloqueia novas conexões (`ALLOW_CONNECTIONS false`), encerra as ativas e usa `DROP DATABASE ... WITH (FORCE)`. O superuser do serviço atende.

**Antes de restaurar, pare a aplicação** que usa o banco alvo (por exemplo, escalando o serviço para 0 no Easypanel). Pools de conexão que reconectam podem interferir: no Postgres as conexões são bloqueadas durante a recriação, mas no MySQL/MariaDB não há bloqueio equivalente, e uma aplicação que reconecta pode criar tabelas no banco novo e fazer o restore falhar no meio.

## Uso

- **Servidores**: status online/offline, versão, revogação de token.
- **Bancos**: ative um banco, defina o cron (presets e campo livre, com prévia), a pasta de destino, a retenção e use **Backup agora**. Bancos que sumiram do inventário ficam marcados como "não encontrado".
- **Histórico**: filtros, logs, download e restauração.
- **Restaurar**: escolha servidor/conexão/banco destino (pode ser outro banco ou outro servidor do mesmo tipo) e **digite o nome do banco alvo** para confirmar. A confirmação também é validada no servidor. O banco alvo é **apagado e recriado** (pare a aplicação antes); se o restore falhar no meio, o banco fica incompleto e o job mostra o erro.

### Chave no S3

```
{pasta}/{banco}/{AAAA-MM-DD_HH-mm-ss}-{6hex}.sql.gz
```

A pasta padrão é `{servidor}/{conexao}`. Placeholders aceitos: `{servidor}`, `{conexao}`, `{banco}`. Cada segmento da chave é sanitizado (caracteres perigosos são substituídos). O primeiro segmento `_central` é **reservado** (era usado pelo antigo backup da central em SQLite) e é escapado se aparecer numa pasta de destino. O sufixo de 6 hex evita colisão entre backups no mesmo segundo. Cada objeto leva metadados S3 (`server`, `connection`, `db-type`, `database`, `created-at`, `db-version`, `job-id`).

### Retenção

Após cada backup bem-sucedido, a central mantém os N mais recentes **com sucesso e verificados** daquele target e apaga o resto do S3. Falhas nunca contam nem disparam remoção, e antes de apagar qualquer coisa a central confere o objeto novo (tamanho no S3 igual ao reportado e SHA-256 registrado). O backup recém-feito nunca é apagado.

### Integridade (SHA-256) e restore

O agente calcula o SHA-256 do `.sql.gz` durante o upload e o reporta; a central o guarda e a interface o mostra. No restore, o agente **baixa o arquivo para um arquivo temporário** (`os.TempDir()`, normalmente `/tmp`), confere o SHA-256 **antes** de apagar o banco alvo, restaura a partir do arquivo temporário e sempre o remove. Assim um objeto corrompido ou adulterado no bucket nunca derruba o banco. Restore sem hash conhecido é recusado. Garanta espaço livre em `/tmp` do agente para o maior backup.

### Restore manual (sem a interface)

```sh
aws s3 cp s3://meu-bucket/servidor/conexao/app/2026-12-22_03-00-00-a1b2c3.sql.gz .
sha256sum 2026-12-22_03-00-00-a1b2c3.sql.gz        # compare com o SHA-256 mostrado no Histórico

# PostgreSQL (crie o banco antes)
createdb -h HOST -U USER app
gunzip -c 2026-12-22_03-00-00-a1b2c3.sql.gz | psql -h HOST -U USER -v ON_ERROR_STOP=1 -d app

# MySQL/MariaDB
mysql -h HOST -u USER -p -e 'CREATE DATABASE app'
gunzip -c 2026-12-22_03-00-00-a1b2c3.sql.gz | mysql -h HOST -u USER -p app
```

## Backup e restauração da central

A central não faz backup de si mesma. O PostgreSQL dela é um banco como qualquer outro: instale um agente no servidor onde ele roda (no mesmo projeto/rede), inclua-o nas conexões (`DB_<n>_*`) e ative o banco em **Bancos** com agenda e retenção. Para restaurar:

1. Pare o app da central.
2. Restaure o backup no Postgres da central: pela interface de outra central, ou manualmente (veja "Restore manual").
3. Suba o app novamente. Os agentes continuam usando os mesmos tokens.

## Segurança

- **Sessões**: cookie HttpOnly assinado, válido por 7 dias. Trocar `ADMIN_PASSWORD` ou `SESSION_SECRET` desloga todo mundo. O logout apaga o cookie no navegador, mas **não revoga** um cookie roubado: se suspeitar de vazamento, troque a senha ou o segredo.
- **Limite de login**: 5 tentativas por IP em 15 minutos; depois disso, novas tentativas são recusadas até a janela expirar (um login bem-sucedido zera o contador).
- **`TRUST_PROXY`** (padrão `true`): o IP do cliente é lido do final de `X-Forwarded-For`. Só é seguro atrás de um proxy que **acrescenta** esse cabeçalho, como o Traefik do Easypanel. Se a central for exposta diretamente, use `TRUST_PROXY=false`, ou qualquer cliente poderá falsificar o IP e burlar o limite.
- **Agente**: tokens são guardados como hash e podem ser revogados; use sempre HTTPS na `CENTRAL_URL`.
- Processos filhos (`pg_dump`, `psql`, `mysqldump`, `mysql`) recebem apenas um ambiente reduzido, nunca o env completo do agente.

## Desenvolvimento

```sh
make test               # testes unitários; sobe um Postgres de teste (central-db) e define TEST_DATABASE_URL
make test-integration   # integração com bancos reais, dentro de um container na rede do compose
make test-down          # derruba o compose de teste e apaga volumes de cache
make test-agent-image   # constrói a imagem do agente e confere pg_dump 18, mysqldump e o usuário não-root
scripts/e2e.sh          # ponta a ponta com as imagens de produção; termina com "E2E OK"
```

`scripts/e2e.sh` sobe MinIO, Postgres 17, MySQL 8, a central e o agente, faz backup e restore real de cada banco, confere os dados e **sempre** desmonta tudo (containers, volumes, rede e as duas imagens `dbbackup-e2e-*`), mesmo em caso de falha. Requer Docker e `curl`; usa `jq` do host ou, se ausente, uma imagem temporária. A interface (`server/web`) compila com `npm ci && npm run build`.

## Limpeza

Os alvos e scripts acima já removem o que criam. Para conferir ou limpar manualmente:

```sh
make test-down
docker compose -f deploy/docker-compose.e2e.yml --profile agent down -v --remove-orphans
docker image rm dbbackup-e2e-server:e2e dbbackup-e2e-agent:e2e dbbackup-test-runner dbbackup-agent-check
docker volume rm dbbackup-test-gocache dbbackup-test-buildcache
docker builder prune -f        # cache de build
docker ps -a; docker volume ls; docker images   # conferência
```
