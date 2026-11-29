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

# .env is data, not code: it is parsed line by line as KEY=VALUE and never handed to
# the shell's evaluator, so commands, substitutions and redirections in it are inert
# (a writable .env must not give code execution as the developer running this helper).
# Supported: blank lines, # comments, optional "export ", and single- or double-quoted
# values; unquoted values end at an inline " #" comment. No expansion is performed here;
# docker compose reads .env itself for ${VAR} interpolation.
load_dotenv() {
  local line key val
  while IFS= read -r line || [ -n "$line" ]; do
    line=${line%$'\r'}
    line=${line#"${line%%[![:space:]]*}"}
    case "$line" in ''|'#'*) continue ;; esac
    line=${line#export[[:space:]]}
    line=${line#"${line%%[![:space:]]*}"}
    case "$line" in *=*) ;; *) continue ;; esac
    key=${line%%=*}
    val=${line#*=}
    key=${key%"${key##*[![:space:]]}"}
    case "$key" in ''|[0-9]*|*[!A-Za-z0-9_]*) continue ;; esac
    val=${val#"${val%%[![:space:]]*}"}
    case "$val" in
      \"*\") val=${val#\"}; val=${val%\"} ;;
      \'*\') val=${val#\'}; val=${val%\'} ;;
      *)
        val=${val%%[[:space:]]#*}
        val=${val%"${val##*[![:space:]]}"}
        ;;
    esac
    export "$key=$val"
  done <"$1"
}
load_dotenv ./.env

# If a host port is taken (another project's stack), use the next free one.
free_port() {
  local p=$1
  # lsof misses ports Docker Desktop publishes for other projects' containers, so ask docker
  # too — and it *sees* the ones this project publishes, as a docker-proxy listener. Taking
  # lsof's word for those walked the stack's own ports upward on every re-run of a live
  # stack (5173 -> 5174), which then broke the session WebSocket, so they count as free:
  # recreating a container keeps its port. Every other project's count as taken.
  local published mine theirs
  published=$(docker ps --format '{{.Label "com.docker.compose.project"}} {{.Ports}}' 2>/dev/null || true)
  mine=$(grep '^discussion-canvas ' <<<"$published" || true)
  theirs=$(grep -v '^discussion-canvas ' <<<"$published" || true)
  while { lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1 && ! grep -q ":$p->" <<<"$mine"; } ||
    grep -q ":$p->" <<<"$theirs"; do
    p=$((p + 1))
  done
  echo "$p"
}
for var in SERVER_PORT:8080 WEB_PORT:5173 MONGO_PORT:27017 BENCH_PORT:8090; do
  name=${var%%:*}; want=${!name:-${var#*:}}; got=$(free_port "$want")
  [ "$got" != "$want" ] && echo "→ port $want busy; $name=$got"
  export "$name=$got"
done

# The server refuses a session WebSocket from an Origin it does not know
# (WS_ORIGINS, default localhost:5173). .env is per-developer and gitignored, so
# its 5173 is whatever each of us wrote once — and the moment the web container
# lands on another port, because 5173 is taken by another project, the canvas
# loads and then never connects, with nothing on screen to say why. So allow the
# port the web container actually got, on top of whatever .env already lists.
# docker-compose.yml passes this to the server; nobody has to edit their .env.
if ! grep -q ",localhost:${WEB_PORT}," <<<",${WS_ORIGINS:-},"; then
  [ "$WEB_PORT" != 5173 ] && echo "→ allowing WebSocket origins on :$WEB_PORT"
  WS_ORIGINS="${WS_ORIGINS:+$WS_ORIGINS,}localhost:${WEB_PORT},127.0.0.1:${WEB_PORT}"
fi
export WS_ORIGINS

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
# Renew it when the manifests or web/Dockerfile change (a new USER, say, leaves the old
# volume owned by someone Vite no longer runs as: EACCES on node_modules/.vite-temp). -V touches anonymous volumes only; mongo-data and
# assets are named, so they are never affected. The stamp is gitignored via *.local.
RENEW=()
WEB_STAMP=.web-deps.local
if [[ " ${SERVICES[*]} " == *" web "* ]]; then
  deps=$(cat web/package.json web/package-lock.json web/Dockerfile 2>/dev/null | shasum | cut -d' ' -f1)
  if [ "$deps" != "$(cat "$WEB_STAMP" 2>/dev/null)" ]; then
    echo "→ web dependencies or image changed; reinstalling in the web container"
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
