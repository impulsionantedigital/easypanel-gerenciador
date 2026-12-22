# Agente (um por servidor Easypanel). Contexto de build: o diretório database-backup/.
# O binário é cross-compilado na arquitetura do builder (amd64/arm64).
FROM --platform=$BUILDPLATFORM golang:1.27-bookworm AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -tags timetzdata -ldflags "-s -w" -o /out/agent ./cmd/agent

FROM debian:bookworm-slim
# Mesmos pacotes do deploy/test-runner.Dockerfile: pg_dump/psql 18 (PGDG) e cliente MariaDB.
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl gnupg tzdata \
 && install -d /usr/share/keyrings \
 && curl -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc | gpg --dearmor -o /usr/share/keyrings/pgdg.gpg \
 && echo "deb [signed-by=/usr/share/keyrings/pgdg.gpg] https://apt.postgresql.org/pub/repos/apt bookworm-pgdg main" > /etc/apt/sources.list.d/pgdg.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends postgresql-client-18 mariadb-client \
 && apt-get purge -y --auto-remove curl gnupg \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --uid 10001 --create-home --shell /usr/sbin/nologin agent
COPY --from=build /out/agent /usr/local/bin/agent
USER agent
WORKDIR /home/agent
ENTRYPOINT ["/usr/local/bin/agent"]
