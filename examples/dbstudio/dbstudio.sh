#!/usr/bin/env bash
# dbstudio — Drizzle Gateway (multi-database Drizzle Studio) at https://studio.db
#
#   dbstudio up                 start the gateway and watcher (the default)
#   dbstudio down               stop everything (saved connections are kept)
#   dbstudio join <name…>       link a container (or every DB on a network) now, and keep it linked
#   dbstudio join --all         link every database container that's running
#   dbstudio leave <name…>      unlink a container/network and forget it
#   dbstudio leave --all        unlink everything and forget all joined names
#   dbstudio auto [on|off]      link databases automatically as they start (default: on)
#   dbstudio dbs                list database containers and their registered databases
#   dbstudio status | logs | open
#
#   --host=NAME                 hostname to serve on, through `alm proxy` (default studio.db;
#                               without alm proxy it's http://localhost:4983)
#
# Linking connects the database container to the `dbstudio` network and adds one
# gateway connection per database inside it ("container/db"), with the user and
# password read from the container's env (POSTGRES_*, MYSQL_*, MARIADB_*, *_FILE).
# Your compose networks are never touched, so `docker compose down` just works.
# Re-run `dbstudio join <container>` to pick up databases created later.
# DBs published on your Mac are reachable as host.docker.internal:<port>.
#
# alm:needs: docker curl
# alm:complete: up[Start the gateway and watcher] down[Stop everything] join[Link a container or network] leave[Unlink and forget a container or network] auto[Link databases as they start] dbs[List databases] status[Show containers] logs[Follow gateway and watcher logs] open[Open in browser] --host=[Hostname to serve on] --help
# alm:complete join: --all[Every running database container] @cmd docker ps --format '{{.Names}}	{{.Image}}' 2>/dev/null | grep -v '^dbstudio-'; docker network ls --format '{{.Name}}	network' 2>/dev/null | grep -Ev '^(bridge|host|none|dbstudio)	'
# alm:complete leave: --all[Unlink everything] @cmd cat "${ALM_SCRIPT_HOME:-$HOME/.config/alm/dbstudio}/targets" 2>/dev/null; docker network inspect -f '{{range .Containers}}{{.Name}}{{"\n"}}{{end}}' dbstudio 2>/dev/null | grep -v '^dbstudio-'
# alm:complete auto: on[Link databases automatically] off[Only link names added with join]
# alm:complete --host: studio.db db.localhost studio.localhost
set -euo pipefail

GW=dbstudio-gateway PROXY=dbstudio-proxy WATCH=dbstudio-watch NET=dbstudio VOL=dbstudio-data
GW_IMAGE=ghcr.io/drizzle-team/gateway:latest WATCH_IMAGE=dbstudio-watch:1
HOST=studio.db
# PROXY is the Caddy container older versions ran on port 80; `alm proxy` replaced it.

if [ -n "${DBSTUDIO_INSIDE:-}" ]; then CONF=/config; API=http://$GW:4983/
else CONF="${ALM_SCRIPT_HOME:-${XDG_CONFIG_HOME:-$HOME/.config}/dbstudio}"; API=http://127.0.0.1:4983/; fi
TARGETS=$CONF/targets

usage() { awk 'NR > 1 { if (/^# alm:/) exit; sub(/^# ?/, ""); print }' "$0"; }
die() { echo "dbstudio: $*" >&2; exit 1; }
log() { echo "${DBSTUDIO_INSIDE:+[$(date +%H:%M:%S)] }$*"; }

CMD="" ALL="" ARGS=()
for arg in "$@"; do
  case "$arg" in
    -h|--help) usage; exit 0 ;;
    --host=*) HOST=${arg#*=} ;;
    --all|-a) ALL=1 ;;
    -*) die "unknown option '$arg' (see --help)" ;;
    *) if [ -z "$CMD" ]; then CMD=$arg; else ARGS+=("$arg"); fi ;;
  esac
done

command -v docker >/dev/null || die "docker not found"
docker info >/dev/null 2>&1 || die "docker daemon not reachable (colima start?)"

ours() { case "$1" in "$GW"|"$PROXY"|"$WATCH") return 0 ;; esac; return 1; }
running() { [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = true ]; }
nets_of() { docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{$n}} {{end}}' "$1" 2>/dev/null; }
members() { docker network inspect -f '{{range .Containers}}{{.Name}} {{end}}' "$1" 2>/dev/null; }
exposed() { docker inspect -f '{{range $p, $_ := .Config.ExposedPorts}}{{$p}} {{end}}' "$1" 2>/dev/null | sed 's#/tcp##g'; }
is_network() { docker network inspect "$1" >/dev/null 2>&1; }
is_container() { docker container inspect "$1" >/dev/null 2>&1; }
auto_on() { [ "$(cat "$CONF/auto" 2>/dev/null || echo on)" != off ]; }
targeted() { [ -s "$TARGETS" ] && grep -qxF -- "$1" "$TARGETS"; }
linked() { case " $(nets_of "$1") " in *" $NET "*) return 0 ;; esac; return 1; }

# ---------------------------------------------------------------- detection

# Prints postgresql|mysql|mariadb for a database container, nothing otherwise.
db_kind() {
  local image p
  image=$(docker inspect -f '{{.Config.Image}}' "$1" 2>/dev/null) || return 0
  case "$image" in
    *mariadb*) echo mariadb; return ;;
    *mysql*|*percona*) echo mysql; return ;;
    *postgres*|*postgis*|*timescale*|*pgvector*|*cockroach*) echo postgresql; return ;;
  esac
  for p in $(exposed "$1"); do
    case "$p" in 5432|6432|26257) echo postgresql; return ;; 3306|3307) echo mysql; return ;; esac
  done
}

# Should this container be linked? (auto mode, or it / its network was joined by name)
wanted() {
  local c=$1 n
  ours "$c" && return 1
  targeted "$c" && return 0
  for n in $(nets_of "$c"); do targeted "$n" && return 0; done
  auto_on && [ -n "$(db_kind "$c")" ]
}

# ---------------------------------------------------------------- gateway API

api() { curl -fsS -X POST "$API" -H 'content-type: application/json' -d "$1"; }
conn_names() { api '{"type":"connections:get-all"}' | jq -r '.data[].name'; }

# Reads KIND DBUSER PASS DB PORT for container $1 from its env (VAR or VAR_FILE).
creds() {
  local c=$1 env p
  KIND=$(db_kind "$c"); DBUSER="" PASS="" DB="" PORT=""
  [ -n "$KIND" ] || return 1
  env=$(docker inspect -f '{{json .Config.Env}}' "$c" | jq 'map(index("=") as $i | select($i) | {key: .[:$i], value: .[$i + 1:]}) | from_entries')
  e() {
    local v f
    v=$(jq -r --arg k "$1" '.[$k] // empty' <<<"$env")
    if [ -z "$v" ]; then
      f=$(jq -r --arg k "$1_FILE" '.[$k] // empty' <<<"$env")
      [ -z "$f" ] || v=$(docker exec "$c" cat "$f" 2>/dev/null | tr -d '\r\n' || true)
    fi
    printf '%s' "$v"
  }
  case "$KIND" in
    postgresql)
      DBUSER=$(e POSTGRES_USER); DBUSER=${DBUSER:-postgres}
      PASS=$(e POSTGRES_PASSWORD); DB=$(e POSTGRES_DB); DB=${DB:-$DBUSER}; PORT=5432 ;;
    *)
      DBUSER=$(e MYSQL_USER); [ -n "$DBUSER" ] || DBUSER=$(e MARIADB_USER)
      PASS=$(e MYSQL_PASSWORD); [ -n "$PASS" ] || PASS=$(e MARIADB_PASSWORD)
      local root; root=$(e MYSQL_ROOT_PASSWORD); [ -n "$root" ] || root=$(e MARIADB_ROOT_PASSWORD)
      # Prefer root when we have it: it sees every database.
      if [ -n "$root" ] || [ -z "$DBUSER" ]; then DBUSER=root PASS=$root; fi
      DB=$(e MYSQL_DATABASE); [ -n "$DB" ] || DB=$(e MARIADB_DATABASE); PORT=3306 ;;
  esac
  for p in $(exposed "$c"); do case "$p" in 5432|6432|26257|3306|3307) PORT=$p; break ;; esac; done
}

# Databases inside container $1 (needs creds). Fails while the server is starting.
list_dbs() {
  local c=$1
  case "$KIND" in
    postgresql)
      docker exec -e PGPASSWORD="$PASS" "$c" psql -h 127.0.0.1 -p "$PORT" -U "$DBUSER" -d "$DB" -XAtc \
        "select datname from pg_database where datallowconn and not datistemplate order by 1" 2>/dev/null \
        | { grep -vx postgres || true; } ;;
    *)
      docker exec -e MYSQL_PWD="$PASS" "$c" sh -c \
        'cli=$(command -v mariadb || command -v mysql) && "$cli" -h 127.0.0.1 -u "$1" -NBe "show databases"' _ "$DBUSER" 2>/dev/null \
        | { grep -vxE 'information_schema|performance_schema|mysql|sys' || true; } ;;
  esac
}

# Add one gateway connection per database in container $1 (skips ones that exist).
register() {
  local c=$1 dbs="" i have d url proto added=0
  creds "$c" || { log "$c: not a recognised Postgres/MySQL image — add it in the UI (host: $c)"; return 0; }
  # Wait for the server to accept connections (fresh containers take a few seconds).
  for i in $(seq 30); do
    dbs=$(list_dbs "$c") && break
    running "$c" || return 0
    sleep 2
  done
  [ -n "$dbs" ] || dbs=$DB
  [ "$dbs" ] || { log "$c: no databases found"; return 0; }
  proto=postgresql; [ "$KIND" = postgresql ] || proto=mysql
  have=$(conn_names)
  for d in $dbs; do
    grep -qxF -- "$c/$d" <<<"$have" && continue
    url=$(jq -rn --arg p "$proto" --arg u "$DBUSER" --arg pw "$PASS" --arg h "$c" --arg po "$PORT" --arg d "$d" \
      '"\($p)://\($u | @uri)\(if $pw != "" then ":" + ($pw | @uri) else "" end)@\($h):\($po)/\($d | @uri)" + (if $p == "postgresql" then "?sslmode=disable" else "" end)')
    if api "$(jq -cn --arg n "$c/$d" --arg k "$KIND" --arg u "$url" '{type:"connections:add",data:{name:$n,dialect:$k,credentials:{url:$u}}}')" >/dev/null; then
      log "registered $c/$d ($KIND, user $DBUSER)"; added=$((added + 1))
    else
      log "could not register $c/$d"
    fi
  done
  # Older dbstudio versions registered one connection named after the container.
  if [ $added -gt 0 ] && grep -qxF -- "$c" <<<"$have"; then
    api "$(api '{"type":"connections:get-all"}' | jq -c --arg n "$c" '{type:"connections:delete",data:(.data[] | select(.name == $n) | .id)}')" >/dev/null || true
  fi
  return 0
}

# ---------------------------------------------------------------- linking

link() {
  local c=$1
  ours "$c" && return 0
  linked "$c" || { docker network connect "$NET" "$c" >/dev/null && log "linked $c"; }
  register "$c"
}

unlink() {
  ours "$1" && return 0
  ! linked "$1" || { docker network disconnect -f "$NET" "$1" >/dev/null 2>&1 && log "unlinked $1"; }
}

link_network() {
  local c
  for c in $(members "$1"); do
    ours "$c" || [ -z "$(db_kind "$c")" ] || link "$c"
  done
}

sync() {
  local c t n
  # Older versions joined the gateway to other networks; that blocks `compose down`.
  for n in $(nets_of "$GW"); do
    [ "$n" = "$NET" ] || { docker network disconnect -f "$n" "$GW" >/dev/null 2>&1 && log "gateway left $n"; }
  done
  for c in $(docker ps --format '{{.Names}}'); do if wanted "$c"; then link "$c" || true; fi; done
  if [ -s "$TARGETS" ]; then
    while read -r t; do if is_network "$t"; then link_network "$t" || true; fi; done <"$TARGETS"
  fi
}

watch() {
  log "watching (auto: $(auto_on && echo on || echo off))"
  sync
  docker events --filter type=container --filter event=start \
    --format '{{.Actor.Attributes.name}}' | while read -r name; do
    if wanted "$name"; then link "$name" & fi
  done
}

# ---------------------------------------------------------------- inside the watcher

inside() {
  local t c k reg
  case "$CMD" in
    __watch) watch ;;
    join)
      if [ -n "$ALL" ]; then
        for c in $(docker ps --format '{{.Names}}'); do
          ours "$c" || [ -z "$(db_kind "$c")" ] || link "$c"
        done
      fi
      for t in "${ARGS[@]+"${ARGS[@]}"}"; do
        if is_container "$t"; then t=$(docker inspect -f '{{.Name}}' "$t"); t=${t#/}; link "$t"
        elif is_network "$t"; then t=$(docker network inspect -f '{{.Name}}' "$t"); link_network "$t"
        else die "no container or network named '$t'"; fi
        targeted "$t" || { echo "$t" >>"$TARGETS"; log "remembered $t (relinked whenever it starts)"; }
      done ;;
    leave)
      if [ -n "$ALL" ]; then
        : >"$TARGETS"
        for c in $(members "$NET"); do unlink "$c"; done
        if auto_on; then log "auto is on, so databases relink when they next start (dbstudio auto off)"; fi
      fi
      for t in "${ARGS[@]+"${ARGS[@]}"}"; do
        if [ -s "$TARGETS" ]; then { grep -vxF -- "$t" "$TARGETS" || true; } >"$TARGETS.tmp"; mv "$TARGETS.tmp" "$TARGETS"; fi
        if is_container "$t"; then unlink "$t"
        elif is_network "$t"; then for c in $(members "$t"); do unlink "$c"; done; fi
      done ;;
    dbs)
      reg=$(conn_names)
      for c in $(docker ps --format '{{.Names}}'); do
        ours "$c" && continue
        k=$(db_kind "$c"); [ -n "$k" ] || continue
        printf '%s  (%s%s)\n' "$c" "$k" "$(linked "$c" && echo ", linked" || echo ", not linked")"
        { grep "^$c/" <<<"$reg" || echo "  (no databases registered)"; } | sed 's/^/  /'
      done
      echo
      echo "auto: $(auto_on && echo on || echo off)   remembered: $(tr '\n' ' ' <"$TARGETS" 2>/dev/null)" ;;
    *) die "unknown command '$CMD'" ;;
  esac
}

if [ -n "${DBSTUDIO_INSIDE:-}" ]; then inside; exit; fi

# ---------------------------------------------------------------- on the host

write_files() {
  mkdir -p "$CONF"; touch "$TARGETS"
  cp "$0" "$CONF/dbstudio.sh"
  rm -f "$CONF/Caddyfile"
}

# The address: https://$HOST through alm proxy when it's there, else the port.
url() {
  if alm proxy --help >/dev/null 2>&1 && u=$(alm proxy url "$HOST" 2>/dev/null); then echo "$u"; else echo "http://localhost:4983"; fi
}

start_watcher() {
  docker image inspect "$WATCH_IMAGE" >/dev/null 2>&1 || {
    echo "building $WATCH_IMAGE (docker cli + bash, jq, curl)…"
    printf 'FROM docker:cli\nRUN apk add --no-cache bash jq curl\n' | docker build -q -t "$WATCH_IMAGE" - >/dev/null
  }
  docker rm -f "$WATCH" >/dev/null 2>&1 || true
  docker run -d --name "$WATCH" --restart unless-stopped --network "$NET" \
    -e DBSTUDIO_INSIDE=1 -v /var/run/docker.sock:/var/run/docker.sock -v "$CONF:/config" \
    "$WATCH_IMAGE" bash /config/dbstudio.sh __watch >/dev/null
}

up() {
  write_files
  docker network inspect "$NET" >/dev/null 2>&1 || docker network create "$NET" >/dev/null
  if ! running "$GW"; then
    docker rm -f "$GW" >/dev/null 2>&1 || true
    docker run -d --name "$GW" --restart unless-stopped \
      --network "$NET" --add-host host.docker.internal:host-gateway \
      -e PORT=4983 -e STORE_PATH=/app -v "$VOL:/app" \
      -p 127.0.0.1:4983:4983 "$GW_IMAGE" >/dev/null
    echo "started $GW"
    for _ in $(seq 30); do curl -fs -o /dev/null "$API" && break; sleep 0.5; done
  fi
  docker rm -f "$PROXY" >/dev/null 2>&1 || true
  if alm proxy --help >/dev/null 2>&1; then
    alm proxy --source=docker -q -- "$GW:4983" "$HOST" || echo "couldn't link $HOST (alm proxy); it's at http://localhost:4983"
  fi
  start_watcher
  echo "started $WATCH"
  sleep 3; docker logs "$WATCH" 2>&1 | sed 's/^\[[0-9:]*\] /  /'
  echo "→ $(url)   (also http://localhost:4983)"
}

# Run a command inside the watcher, refreshing it first if this script changed.
delegate() {
  running "$WATCH" || die "not running (dbstudio up)"
  if ! cmp -s "$0" "$CONF/dbstudio.sh"; then write_files; start_watcher; sleep 1; fi
  docker exec "$WATCH" bash /config/dbstudio.sh "$@" | sed 's/^\[[0-9:]*\] //'
}

case "${CMD:-up}" in
  up) up ;;
  down)
    docker rm -f "$WATCH" "$PROXY" "$GW" >/dev/null 2>&1 || true
    echo "stopped (connections kept in volume $VOL)" ;;
  join|leave)
    [ -n "$ALL" ] || [ ${#ARGS[@]} -gt 0 ] || die "usage: dbstudio $CMD <container|network…> | --all"
    delegate "$CMD" ${ALL:+--all} "${ARGS[@]+"${ARGS[@]}"}" ;;
  auto)
    case "${ARGS[0]:-}" in
      on|off)
        mkdir -p "$CONF"; echo "${ARGS[0]}" >"$CONF/auto"; echo "auto: ${ARGS[0]}"
        if running "$WATCH"; then start_watcher; fi ;;
      "") echo "auto: $(auto_on && echo on || echo off)" ;;
      *) die "usage: dbstudio auto [on|off]" ;;
    esac ;;
  dbs) delegate dbs ;;
  status)
    docker ps -a --filter "name=^dbstudio-" --format 'table {{.Names}}\t{{.Status}}\t{{.Ports}}'
    echo "linked: $(members "$NET" | tr ' ' '\n' | grep -v '^dbstudio-' | xargs)"
    echo "auto: $(auto_on && echo on || echo off)" ;;
  logs) docker logs -f --tail 50 "$WATCH" & docker logs -f --tail 20 "$GW"; wait ;;
  open) u=$(url); open "$u" 2>/dev/null || xdg-open "$u" ;;
  *) die "unknown command '$CMD' (see --help)" ;;
esac
