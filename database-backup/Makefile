COMPOSE := docker compose -f deploy/docker-compose.test.yml
RUNNER  := dbbackup-test-runner
NETWORK := dbbackup-test_default
# Postgres de teste da central (cada teste cria e apaga o próprio banco nele)
TEST_DATABASE_URL ?= postgres://postgres:secret@127.0.0.1:5440/postgres?sslmode=disable

.PHONY: test test-integration test-down test-agent-image

test:
	$(COMPOSE) up -d --wait central-db
	TEST_DATABASE_URL='$(TEST_DATABASE_URL)' go test ./...

test-integration:
	$(COMPOSE) up -d --wait central-db minio mysql8 mariadb postgres14 postgres17 postgres18
	$(COMPOSE) run --rm minio-init
	docker build -q -t $(RUNNER) -f deploy/test-runner.Dockerfile deploy
	docker run --rm --network $(NETWORK) \
	  -v "$(CURDIR)":/src -v dbbackup-test-gocache:/go -v dbbackup-test-buildcache:/root/.cache/go-build \
	  -e TEST_MINIO_ENDPOINT=minio:9000 -e TEST_PG14=postgres14:5432 -e TEST_PG17=postgres17:5432 -e TEST_PG18=postgres18:5432 \
	  -e TEST_MYSQL8=mysql8:3306 -e TEST_MARIADB=mariadb:3306 \
	  -e TEST_DATABASE_URL='postgres://postgres:secret@central-db:5432/postgres?sslmode=disable' \
	  $(RUNNER) go test -tags=integration ./...

test-down:
	$(COMPOSE) down -v
	-docker volume rm dbbackup-test-gocache dbbackup-test-buildcache

# Confere as versões dos clientes na imagem do agente (a verificação real de dump/restore é scripts/e2e.sh).
test-agent-image:
	docker build -q -t dbbackup-agent-check -f deploy/agent.Dockerfile .
	docker run --rm --entrypoint pg_dump dbbackup-agent-check --version | grep -q ' 18\.'
	docker run --rm --entrypoint mysqldump dbbackup-agent-check --version
	docker run --rm --entrypoint id dbbackup-agent-check -u | grep -qx 10001
	docker image rm dbbackup-agent-check
