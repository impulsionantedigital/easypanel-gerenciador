#!/usr/bin/env bash
# E2E: central + agente reais (imagens de produção) contra MinIO, Postgres 17 e MySQL 8.
# Sempre derruba tudo e remove as imagens e volumes ao terminar.
set -euo pipefail

cd "$(dirname "$0")/.."
DC=(docker compose -f deploy/docker-compose.e2e.yml --profile agent)
BASE=http://127.0.0.1:18080
JAR=$(mktemp)
JQ_IMAGE=ghcr.io/jqlang/jq:latest
USED_JQ_IMAGE=0

cleanup() {
  rc=$?
  set +e
  [ "$rc" -ne 0 ] && { echo "--- falha (rc=$rc); logs do agente e da central ---"; "${DC[@]}" logs --tail=40 agent server 2>&1; }
  "${DC[@]}" down -v --remove-orphans >/dev/null 2>&1
  docker image rm dbbackup-e2e-server:e2e dbbackup-e2e-agent:e2e >/dev/null 2>&1
  [ "$USED_JQ_IMAGE" = 1 ] && docker image rm "$JQ_IMAGE" >/dev/null 2>&1
  rm -f "$JAR"
  exit "$rc"
}
trap cleanup EXIT

if command -v jq >/dev/null 2>&1; then
  jqf() { jq "$@"; }
else
  USED_JQ_IMAGE=1
  jqf() { docker run --rm -i "$JQ_IMAGE" "$@"; }
fi

api() { # api METHOD PATH [JSON]
  local m=$1 p=$2; shift 2
  if [ $# -gt 0 ]; then
    curl -fsS -X "$m" -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' -d "$1" "$BASE$p"
  else
    curl -fsS -X "$m" -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' "$BASE$p"
  fi
}

wait_job() { # wait_job ID -> falha se não terminar com success em 180s
  local id=$1 deadline=$((SECONDS + 180)) st
  while [ $SECONDS -lt $deadline ]; do
    st=$(api GET "/api/admin/jobs/$id" | jqf -r .status)
    case "$st" in
      success) return 0 ;;
      failed|expired) echo "job $id terminou com $st:"; api GET "/api/admin/jobs/$id" | jqf -r '.error, .log'; return 1 ;;
    esac
    sleep 2
  done
  echo "timeout esperando o job $id"; return 1
}

echo "==> build e subida de minio, bancos e central"
"${DC[@]}" build --quiet >/dev/null
"${DC[@]}" up -d --wait minio central-db postgres17 mysql8 server
"${DC[@]}" up minio-init >/dev/null

echo "==> login e cadastro do agente"
for _ in $(seq 1 30); do curl -s -o /dev/null "$BASE/" && break; sleep 1; done
api POST /api/login '{"user":"admin","password":"e2e-admin-password"}' >/dev/null
resp=$(api POST /api/admin/agents '{"name":"e2e"}')
AGENT_ID=$(echo "$resp" | jqf -r .agent.id)
export AGENT_TOKEN=$(echo "$resp" | jqf -r .token)
[ -n "$AGENT_TOKEN" ] && [ "$AGENT_TOKEN" != null ]

echo "==> sementes nos bancos"
"${DC[@]}" exec -T postgres17 psql -U postgres -v ON_ERROR_STOP=1 -c 'CREATE DATABASE appdb' >/dev/null
"${DC[@]}" exec -T postgres17 psql -U postgres -d appdb -v ON_ERROR_STOP=1 \
  -c 'CREATE TABLE t(id int primary key, v text)' -c "INSERT INTO t VALUES (1,'um'),(2,'dois'),(3,'tres')" >/dev/null
"${DC[@]}" exec -T mysql8 mysql -uroot -psecret -e 'CREATE DATABASE appdb' 2>/dev/null
"${DC[@]}" exec -T mysql8 mysql -uroot -psecret appdb 2>/dev/null \
  -e "CREATE TABLE t(id int primary key, v text); INSERT INTO t VALUES (1,'um'),(2,'dois'),(3,'tres')"

echo "==> subindo o agente"
"${DC[@]}" up -d agent

echo "==> aguardando inventário"
find_target() { api GET /api/admin/targets | jqf -r --arg c "$1" '.[] | select(.connection==$c and .database=="appdb" and (.missing|not)) | .id' | head -1; }
for conn in pg my; do
  id=""
  for _ in $(seq 1 60); do
    id=$(find_target $conn)
    [ -n "$id" ] && break
    sleep 2
  done
  [ -n "$id" ] || { echo "target $conn/appdb não apareceu"; exit 1; }
  eval "TID_$conn=$id"
done

run_case() { # run_case CONN "SQL de contagem" "SQL de inserção extra"
  local conn=$1 count=$2 extra=$3 tvar=TID_$1
  sql() { if [ "$conn" = pg ]; then "${DC[@]}" exec -T postgres17 psql -U postgres -d appdb -tAq -c "$1"; else "${DC[@]}" exec -T mysql8 mysql -uroot -psecret appdb -N -s -e "$1" 2>/dev/null; fi; }
  echo "==> [$conn] habilitar e rodar backup"
  api PUT "/api/admin/targets/${!tvar}" '{"enabled":true,"cron":"0 3 * * *","folder_tpl":"{servidor}/{conexao}","retention":3}' >/dev/null
  local job; job=$(api POST "/api/admin/targets/${!tvar}/run" | jqf -r .id)
  wait_job "$job"
  echo "==> [$conn] inserir linha extra e restaurar"
  sql "$extra"
  [ "$(sql "$count")" = 4 ] || { echo "[$conn] esperava 4 linhas antes do restore"; return 1; }
  local rj; rj=$(api POST "/api/admin/jobs/$job/restore" \
    "{\"agent_id\":$AGENT_ID,\"connection\":\"$conn\",\"database\":\"appdb\",\"confirm\":\"appdb\"}" | jqf -r .id)
  wait_job "$rj"
  [ "$(sql "$count")" = 3 ] || { echo "[$conn] linha extra não sumiu"; return 1; }
  [ "$(sql "SELECT v FROM t WHERE id=2")" = dois ] || { echo "[$conn] dados originais ausentes"; return 1; }
  [ "$(sql "SELECT count(*) FROM t WHERE id=99")" = 0 ] || { echo "[$conn] linha 99 presente"; return 1; }
  echo "==> [$conn] OK"
}

run_case pg "SELECT count(*) FROM t" "INSERT INTO t VALUES (99,'extra')"
run_case my "SELECT count(*) FROM t" "INSERT INTO t VALUES (99,'extra')"

echo "==> recriar o container da central e conferir que os dados continuam no Postgres"
"${DC[@]}" up -d --force-recreate --no-deps server
for _ in $(seq 1 30); do curl -s -o /dev/null "$BASE/" && break; sleep 1; done
[ "$(api GET /api/admin/agents | jqf -r '[.[] | select(.name=="e2e")] | length')" = 1 ] \
  || { echo "servidor e2e sumiu após recriar a central"; exit 1; }
[ "$(api GET "/api/admin/jobs/$(api GET '/api/admin/jobs?limit=1' | jqf -r '.[0].id')" | jqf -r .status)" = success ] \
  || { echo "histórico de jobs perdido após recriar a central"; exit 1; }
echo "==> persistência OK"

echo "E2E OK"
