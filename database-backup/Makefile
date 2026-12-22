COMPOSE := docker compose -f deploy/docker-compose.test.yml
RUNNER  := dbbackup-test-runner
NETWORK := dbbackup-test_default

.PHONY: test test-integration test-down

test:
	go test ./...

test-integration:
	$(COMPOSE) up -d --wait minio mysql8 mariadb postgres14 postgres17
	$(COMPOSE) run --rm minio-init
	docker build -q -t $(RUNNER) -f deploy/test-runner.Dockerfile deploy
	docker run --rm --network $(NETWORK) \
	  -v "$(CURDIR)":/src -v dbbackup-test-gocache:/go -v dbbackup-test-buildcache:/root/.cache/go-build \
	  -e TEST_MINIO_ENDPOINT=minio:9000 -e TEST_PG14=postgres14:5432 -e TEST_PG17=postgres17:5432 \
	  -e TEST_MYSQL8=mysql8:3306 -e TEST_MARIADB=mariadb:3306 \
	  $(RUNNER) go test -tags=integration ./...

test-down:
	$(COMPOSE) down -v
	-docker volume rm dbbackup-test-gocache dbbackup-test-buildcache
