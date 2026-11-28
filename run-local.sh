#!/bin/bash
# Everything, locally, via docker compose: server + mongo + web.
#
#   ./run-local.sh        # build and start the whole stack, then wait for the server
#   ./run-local.sh -s     # server + mongo only (no web)
#   ./run-local.sh -l     # start, then follow the logs
#   ./run-local.sh -b     # also start the agent-loop test bench (http://localhost:8090)
#   ./run-local.sh -d     # stop the stack (data volumes are kept)
#   ./run-local.sh -w     # stop the stack and wipe mongo + asset volumes
#
# Secrets come from .env (copied from .env.example on first run).
# web/package.json changed since the last run? the web container's node_modules is
# rebuilt automatically; nothing to install on the host.
set -e
cd "$(dirname "$0")"

if ! docker info >/dev/null 2>&1; then
  if command -v colima >/dev/null; then
    echo "→ starting colima"
    colima start
    docker context use colima >/dev/null 2>&1 || true
  else
    printf "→ starting Docker Desktop "
    open -a Docker 2>/dev/null || { echo "— start your Docker daemon and re-run"; exit 1; }
    for _ in $(seq 1 90); do docker info >/dev/null 2>&1 && break; printf "."; sleep 2; done
    echo
  fi
  docker info >/dev/null 2>&1 || { echo "Docker daemon is not reachable"; exit 1; }
fi

ARG="${1:-}"
case "$ARG" in
  -d) docker compose --profile bench down; exit 0 ;;
  -w) docker compose --profile bench down -v; exit 0 ;;
esac
SERVER_ONLY=; [[ $ARG == -*s* ]] && SERVER_ONLY=1
LOGS=;        [[ $ARG == -*l* ]] && LOGS=1
BENCH=;       [[ $ARG == -*b* ]] && BENCH=1

if [ ! -f .env ]; then
  cp .env.example .env
  echo "→ created .env from .env.example; fill in API keys, then re-run"
fi
set -a; . ./.env; set +a

# If a host port is taken (another project's stack), use the next free one.
free_port() {
  local p=$1
  # lsof misses ports Docker Desktop publishes for other projects' containers, so ask docker too
  # (this project's own containers are skipped: re-running keeps their ports).
  local docker_ports
  docker_ports=$(docker ps --format '{{.Label "com.docker.compose.project"}} {{.Ports}}' 2>/dev/null | grep -v '^discussion-canvas ')
  while lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1 || grep -q ":$p->" <<<"$docker_ports"; do p=$((p + 1)); done
  echo "$p"
}
for var in SERVER_PORT:8080 WEB_PORT:5173 MONGO_PORT:27017 BENCH_PORT:8090; do
  name=${var%%:*}; want=${!name:-${var#*:}}; got=$(free_port "$want")
  [ "$got" != "$want" ] && echo "→ port $want busy; $name=$got"
  export "$name=$got"
done

SERVICES=(server mongo)
if [ -z "$SERVER_ONLY" ]; then
  if [ -f web/package.json ]; then
    SERVICES+=(web)
  else
    echo "→ web/package.json not found yet; starting server + mongo only"
  fi
fi

[ -n "$BENCH" ] && SERVICES+=(bench)

# The web container keeps its node_modules in an anonymous volume (see web/Dockerfile),
# and compose hands that volume to the recreated container — so --build alone installs
# new dependencies into the image where Vite never sees them ("Failed to resolve import").
# Renew it when the manifests change. -V touches anonymous volumes only; mongo-data and
# assets are named, so they are never affected. The stamp is gitignored via *.local.
RENEW=()
WEB_STAMP=.web-deps.local
if [[ " ${SERVICES[*]} " == *" web "* ]]; then
  deps=$(cat web/package.json web/package-lock.json 2>/dev/null | shasum | cut -d' ' -f1)
  if [ "$deps" != "$(cat "$WEB_STAMP" 2>/dev/null)" ]; then
    echo "→ web dependencies changed; reinstalling in the web container"
    RENEW=(-V)
  fi
fi

echo "→ docker compose up: ${SERVICES[*]}"
docker compose up -d --build "${RENEW[@]}" "${SERVICES[@]}"
[ -n "${deps:-}" ] && printf '%s' "$deps" >"$WEB_STAMP"

SERVER_URL="http://localhost:${SERVER_PORT:-8080}"
printf "→ waiting for %s/api/health " "$SERVER_URL"
for _ in $(seq 1 60); do
  if curl -fsS "$SERVER_URL/api/health" >/dev/null 2>&1; then
    echo "ok"; break
  fi
  printf "."; sleep 1
done
curl -fsS "$SERVER_URL/api/health" >/dev/null 2>&1 || {
  echo " server did not come up; last logs:"; docker compose logs --tail 50 server; exit 1; }

echo "  server  $SERVER_URL"
echo "  mongo   mongodb://127.0.0.1:${MONGO_PORT:-27017}"
[[ " ${SERVICES[*]} " == *" web "* ]] && echo "  web     http://localhost:${WEB_PORT:-5173}"
[ -n "$BENCH" ] && echo "  bench   http://localhost:${BENCH_PORT:-8090}"
echo "  stop:   ./run-local.sh -d"

[ -n "$LOGS" ] && docker compose logs -f "${SERVICES[@]}"
exit 0
