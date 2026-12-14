#!/usr/bin/env bash
# serve — run any project (or a plain folder) in the background on its own port, and manage them
#
#   serve [DIR]               work out how to run DIR (default: here), ask if there's a choice, start it
#   serve dev [DIR]           the dev server       (bun dev, npm run dev, go run ., uvicorn --reload …)
#   serve start [DIR]         the start script     (npm start, …)
#   serve build [DIR]         build, then start    (or build, then preview)
#   serve preview [DIR]       build, then preview
#   serve static [DIR]        serve files as they are (bunx serve; DIR defaults to dist/, build/ or out/)
#   serve run [DIR] -- CMD…   run your own command; $PORT holds the port
#   serve detect [DIR]        show what each mode would run, start nothing
#
#   serve ls                  list servers: port, status, uptime, folder
#   serve stop [NAME|PORT]    stop one (default: the ones started from here); --all stops every one
#   serve restart [NAME]      stop and start again, same command and port
#   serve logs [NAME] [-f]    show (or follow) its output
#   serve open [NAME]         open it in the browser
#   serve rm NAME…            stop it and forget it;  serve prune  forgets every stopped one
#
# Options when starting:
#   -p, --port N     use port N, and keep using it for this folder and mode
#                    (default: its last port, else the first free one from 42000;
#                    set SERVE_PORT_BASE to start elsewhere)
#   -n, --name NAME  name it (default: the folder's name)
#   -d, --dup        start another copy even if this folder and mode is already running
#   -y, --yes        don't ask; use the last choice for this folder, else the first option
#   -w, --wait SECS  wait this long for it to listen (default 60; 0 = don't wait)
#   --fg             run in the foreground instead
#   -o, --open       open it in the browser once it's up
#   --proxy NAME     also serve it at https://NAME (or http://NAME), through `alm proxy`;
#                    remembered, and the link follows it to any new port
#
# The port goes to the server as $PORT, and as --port / -p / -l for tools that
# ignore $PORT (vite, next, astro, nuxt, angular, wrangler, serve). If a server
# picks its own port anyway, serve finds the port it really listens on.
# Servers keep running after you close the terminal. State and logs live in
# $ALM_SCRIPT_HOME (~/.config/alm/serve).
#
# alm:complete: dev[Run the dev server] start[Run the start script] build[Build, then start] preview[Build, then preview] static[Serve files as they are] run[Run your own command with $PORT] detect[Show what each mode would run] ls[List servers] stop[Stop a server] restart[Restart a server] logs[Show a server's output] open[Open in the browser] rm[Stop and forget a server] prune[Forget stopped servers] -p[Port] --port -n[Name] --name -y[Don't ask] --yes -d[Start another copy] --dup -w[Seconds to wait for it to listen] --wait --fg[Run in the foreground] -o[Open in the browser] --open --proxy=[Also serve it at https://NAME] --help @dirs
# alm:complete dev: @dirs
# alm:complete start: @dirs
# alm:complete build: @dirs
# alm:complete preview: @dirs
# alm:complete static: @dirs
# alm:complete run: @dirs
# alm:complete detect: @dirs
# alm:complete stop: --all[Stop every server] @cmd ls "${ALM_SCRIPT_HOME:-$HOME/.config/alm/serve}/instances" 2>/dev/null | sed 's/\.env$//'
# alm:complete restart: @cmd ls "${ALM_SCRIPT_HOME:-$HOME/.config/alm/serve}/instances" 2>/dev/null | sed 's/\.env$//'
# alm:complete logs: -f[Follow] @cmd ls "${ALM_SCRIPT_HOME:-$HOME/.config/alm/serve}/instances" 2>/dev/null | sed 's/\.env$//'
# alm:complete open: @cmd ls "${ALM_SCRIPT_HOME:-$HOME/.config/alm/serve}/instances" 2>/dev/null | sed 's/\.env$//'
# alm:complete rm: @cmd ls "${ALM_SCRIPT_HOME:-$HOME/.config/alm/serve}/instances" 2>/dev/null | sed 's/\.env$//'
# alm:complete -p: 42000 42001 42002 43000 44000
# alm:complete --port: 42000 42001 42002 43000 44000
set -euo pipefail

usage() { awk 'NR > 1 { if (/^# alm:/) exit; sub(/^# ?/, ""); print }' "$0"; }
die() { echo "serve: $*" >&2; exit 1; }
say() { echo "$*" >&2; }

STATE=${ALM_SCRIPT_HOME:-${XDG_CONFIG_HOME:-$HOME/.config}/alm/serve}
INST=$STATE/instances
LOGS=$STATE/logs
mkdir -p "$INST" "$LOGS"

if [ -t 1 ]; then B=$'\e[1m' D=$'\e[2m' G=$'\e[32m' C=$'\e[36m' R=$'\e[0m'; else B= D= G= C= R=; fi
pretty() { case "$1" in "$HOME"/*) printf '~%s' "${1#"$HOME"}" ;; *) printf '%s' "$1" ;; esac; }

# ---------------------------------------------------------------- detection --

# pkg_scripts DIR: "name<TAB>command" for each package.json script.
pkg_scripts() {
  if command -v jq >/dev/null 2>&1; then
    jq -r '.scripts // {} | to_entries[] | "\(.key)\t\(.value)"' "$1/package.json" 2>/dev/null || true
  elif command -v node >/dev/null 2>&1; then
    node -e 'const s=require(process.argv[1]).scripts||{};for(const k in s)console.log(k+"\t"+s[k])' "$1/package.json" 2>/dev/null || true
  fi
}

pkg_manager() {
  local d=$1
  if [ -f "$d/bun.lock" ] || [ -f "$d/bun.lockb" ]; then echo bun
  elif [ -f "$d/pnpm-lock.yaml" ]; then echo pnpm
  elif [ -f "$d/yarn.lock" ]; then echo yarn
  elif [ -f "$d/package-lock.json" ]; then echo npm
  elif grep -q '"packageManager": *"pnpm' "$d/package.json" 2>/dev/null; then echo pnpm
  elif grep -q '"packageManager": *"yarn' "$d/package.json" 2>/dev/null; then echo yarn
  elif command -v bun >/dev/null 2>&1; then echo bun
  else echo npm; fi
}

# port_args SCRIPT: the flag that sets the port, for tools that ignore $PORT.
port_args() {
  local s=$1
  s=$(printf '%s' "$s" | sed -E 's/^([A-Za-z_][A-Za-z0-9_]*=[^ ]* +)*//; s/^cross-env( +[A-Za-z_][A-Za-z0-9_]*=[^ ]*)* +//; s/^(bunx|npx|pnpm exec|pnpm dlx|yarn dlx) +//')
  case "$s" in
    *"&&"*|*"||"*|*";"*|*"|"*|concurrently*|turbo*|nx*|run-p*|npm-run-all*) ;; # several commands: leave them alone
    vite|vite\ *|astro\ *|nuxt\ *|nuxi\ *|ng\ serve*|wrangler\ *|remix\ vite:*|react-router\ dev*|svelte-kit\ *)
      [[ $s == vite* || $s == remix\ vite* || $s == react-router* ]] && { echo '--port $PORT --strictPort'; return; }
      echo '--port $PORT' ;;
    next\ *) echo '-p $PORT' ;;
    serve|serve\ *) echo '-l $PORT' ;;
  esac
}

# pkg_run PM DIR SCRIPT: the command that runs a package.json script with the port.
pkg_run() {
  local pm=$1 dir=$2 name=$3 body extra
  body=$(pkg_scripts "$dir" | awk -F '\t' -v k="$name" '$1 == k { sub(/^[^\t]*\t/, ""); print; exit }')
  extra=$(port_args "$body")
  case "$pm" in
    npm) printf 'npm run %s%s' "$name" "${extra:+ -- $extra}" ;;
    yarn) printf 'yarn %s%s' "$name" "${extra:+ $extra}" ;;
    *) printf '%s run %s%s' "$pm" "$name" "${extra:+ $extra}" ;;
  esac
}

static_cmd() { # DIR
  local d=${1:-.}
  if command -v bunx >/dev/null 2>&1; then printf 'bunx serve %q -l $PORT' "$d"
  elif command -v npx >/dev/null 2>&1; then printf 'npx --yes serve %q -l $PORT' "$d"
  else printf 'python3 -m http.server $PORT -d %q' "$d"; fi
}

py_runner() { # DIR
  local d=$1
  if command -v uv >/dev/null 2>&1 && { [ -f "$d/uv.lock" ] || [ -f "$d/pyproject.toml" ]; }; then echo "uv run"
  elif [ -x "$d/.venv/bin/python" ]; then echo ".venv/bin/python -m"
  else echo "python3 -m"; fi
}

# options DIR: one "mode<TAB>command<TAB>what it is" line per way to run DIR.
options() {
  local d=$1 found
  found=$(code_options "$d")
  [ -z "$found" ] || printf '%s\n' "$found"
  [ -n "$found" ] && found=1 || found=0
  site_options "$d" "$found"
}

code_options() {
  local d=$1 pm s py app
  if [ -f "$d/package.json" ]; then
    pm=$(pkg_manager "$d")
    local scripts; scripts=$(pkg_scripts "$d" | cut -f1)
    has() { printf '%s\n' "$scripts" | grep -qx "$1"; }
    if has dev; then printf 'dev\t%s\t%s dev server\n' "$(pkg_run "$pm" "$d" dev)" "$pm"
    elif has serve; then printf 'dev\t%s\t%s serve script\n' "$(pkg_run "$pm" "$d" serve)" "$pm"
    elif has develop; then printf 'dev\t%s\t%s develop script\n' "$(pkg_run "$pm" "$d" develop)" "$pm"; fi
    has start && printf 'start\t%s\tstart script\n' "$(pkg_run "$pm" "$d" start)"
    if has build && has start; then printf 'build\t%s run build && %s\tbuild, then start\n' "$pm" "$(pkg_run "$pm" "$d" start)"; fi
    if has preview; then
      if has build; then printf 'preview\t%s run build && %s\tbuild, then preview\n' "$pm" "$(pkg_run "$pm" "$d" preview)"
      else printf 'preview\t%s\tpreview\n' "$(pkg_run "$pm" "$d" preview)"; fi
    fi
  fi
  if [ -f "$d/deno.json" ] || [ -f "$d/deno.jsonc" ]; then
    grep -q '"dev"' "$d"/deno.json* 2>/dev/null && printf 'dev\tdeno task dev\tdeno task\n'
    grep -q '"start"' "$d"/deno.json* 2>/dev/null && printf 'start\tdeno task start\tdeno task\n'
  fi
  if [ -f "$d/go.mod" ]; then
    if [ -f "$d/.air.toml" ] && command -v air >/dev/null 2>&1; then printf 'dev\tair\tgo, live reload (air)\n'
    else printf 'dev\tgo run .\tgo run\n'; fi
    printf 'build\tgo build -o "$SERVE_BIN" . && exec "$SERVE_BIN"\tgo build, then run the binary\n'
  fi
  if [ -f "$d/manage.py" ]; then
    py=$(py_runner "$d")
    [ "$py" = "uv run" ] && py="uv run python" || py=${py% -m}
    printf 'dev\t%s manage.py runserver 127.0.0.1:$PORT\tdjango\n' "$py"
  elif [ -f "$d/pyproject.toml" ] || [ -f "$d/requirements.txt" ] || ls "$d"/*.py >/dev/null 2>&1; then
    py=$(py_runner "$d")
    local deps; deps=$(cat "$d/pyproject.toml" "$d/requirements.txt" 2>/dev/null | tr 'A-Z' 'a-z' || true)
    app=
    for f in main.py app.py server.py app/main.py src/main.py; do [ -f "$d/$f" ] && { app=$f; break; }; done
    if [ -n "$app" ] && { [[ $deps == *fastapi* ]] || [[ $deps == *uvicorn* ]] || grep -q 'FastAPI(' "$d/$app" 2>/dev/null; }; then
      local mod=${app%.py}; mod=${mod//\//.}; mod=${mod#src.}
      printf 'dev\t%s uvicorn %s:app --reload --port $PORT\tfastapi (uvicorn --reload)\n' "$py" "$mod"
      printf 'start\t%s uvicorn %s:app --host 0.0.0.0 --port $PORT\tfastapi (uvicorn)\n' "$py" "$mod"
    elif [ -n "$app" ] && { [[ $deps == *flask* ]] || grep -q 'Flask(' "$d/$app" 2>/dev/null; }; then
      printf 'dev\t%s flask --app %s run --debug --port $PORT\tflask\n' "$py" "${app%.py}"
    elif [ -n "$app" ] && { [[ $deps == *streamlit* ]] || grep -q 'import streamlit' "$d/$app" 2>/dev/null; }; then
      printf 'dev\t%s streamlit run %s --server.port $PORT\tstreamlit\n' "$py" "$app"
    elif [ -n "$app" ]; then
      [ "$py" = "uv run" ] && py="uv run python" || py=${py% -m}
      printf 'dev\t%s %s\tpython %s ($PORT is set)\n' "$py" "$app" "$app"
    fi
  fi
  if [ -f "$d/Cargo.toml" ]; then
    printf 'dev\tcargo run\tcargo run\n'
    printf 'build\tcargo run --release\tcargo, release build\n'
  fi
  if [ -f "$d/Makefile" ]; then
    for t in dev serve run start; do
      grep -qE "^$t:" "$d/Makefile" && { printf 'dev\tmake %s\tMakefile target\n' "$t"; break; }
    done
  fi
}

site_options() { # DIR FOUND
  local d=$1 found=$2 s
  # Static files: a built folder, or the folder itself.
  for s in dist build out public _site; do
    [ -f "$d/$s/index.html" ] && { printf 'static\t%s\tfiles in %s/\n' "$(static_cmd "$s")" "$s"; return; }
  done
  # The folder itself, when it is a site or there is nothing else to run.
  if [ -f "$d/index.html" ] || [ "$found" = 0 ]; then
    printf 'static\t%s\tfiles in this folder\n' "$(static_cmd .)"
  fi
}

# ---------------------------------------------------------------- instances --

inst_file() { printf '%s/%s.env' "$INST" "$1"; }

load() { # NAME → NAME DIR CMD PORT PID MODE STARTED
  local f; f=$(inst_file "$1")
  [ -f "$f" ] || die "no server named '$1' (see: serve ls)"
  NAME= DIR= CMD= PORT= PID= MODE= STARTED= PROXY=
  # shellcheck disable=SC1090
  . "$f"
}

save() {
  {
    printf 'NAME=%q\nDIR=%q\nCMD=%q\nPORT=%q\nPID=%q\nMODE=%q\nSTARTED=%q\nPROXY=%q\n' "$NAME" "$DIR" "$CMD" "$PORT" "$PID" "$MODE" "$STARTED" "${PROXY:-}"
  } >"$(inst_file "$NAME")"
}

# The address to show: its alm proxy name when it has one, else localhost.
url_of() {
  local u=${PROXY:-}
  # Linked some other way (alm proxy NAME host)? Show that name too.
  [ -n "$u" ] || u=$(alm proxy url --source=serve "$NAME" 2>/dev/null) || u=
  if [ -n "$u" ]; then printf '%s' "$u"; else printf 'http://localhost:%s' "$PORT"; fi
}

# link_proxy NAME HOST: serve NAME at HOST through alm proxy, and remember the URL.
link_proxy() {
  alm proxy --source=serve -q -- "$1" "$2" || { say "${D}couldn't link $2 (alm proxy)${R}"; return 0; }
  load "$1"; PROXY=$(alm proxy url "$1" 2>/dev/null || true); save
}
unlink_proxy() { alm proxy rm --source=serve -q "$1" >/dev/null 2>&1 || true; }

names() { local f; for f in "$INST"/*.env; do [ -f "$f" ] && basename "$f" .env; done | sort; return 0; }

running() { [ -n "${1:-}" ] && kill -0 -- "-$1" 2>/dev/null; }

group_pids() { { ps -axo pid=,pgid= || true; } | awk -v g="$1" '$2 == g { print $1 }' | paste -sd, -; }

# listen_ports PGID: TCP ports the server's processes listen on.
listen_ports() {
  local pids; pids=$(group_pids "$1")
  [ -n "$pids" ] || return 0
  { lsof -nP -a -p "$pids" -iTCP -sTCP:LISTEN 2>/dev/null || true; } | awk 'NR > 1 { n = split($9, a, ":"); print a[n] }' | sort -un | paste -sd, -
}

port_busy() { lsof -nP -iTCP:"$1" -sTCP:LISTEN -t >/dev/null 2>&1; }

port_taken() { # by a listener, or by a server of ours that is still starting
  port_busy "$1" && return 0
  local n
  for n in $(names); do
    (load "$n"; [ "$PORT" = "$1" ] && running "$PID") && return 0
  done
  return 1
}

PORT_BASE=${SERVE_PORT_BASE:-42000}
[[ $PORT_BASE =~ ^[0-9]+$ ]] || PORT_BASE=42000

free_port() { local p=${1:-$PORT_BASE}; while port_taken "$p"; do p=$((p + 1)); done; echo "$p"; }

uptime_of() {
  local s=$(( $(date +%s) - $1 ))
  if [ $s -lt 60 ]; then echo "${s}s"; elif [ $s -lt 3600 ]; then echo "$((s / 60))m"
  elif [ $s -lt 86400 ]; then echo "$((s / 3600))h$(( s % 3600 / 60 ))m"; else echo "$((s / 86400))d$(( s % 86400 / 3600 ))h"; fi
}

open_url() {
  if command -v open >/dev/null 2>&1; then open "$1"
  elif command -v xdg-open >/dev/null 2>&1; then xdg-open "$1" >/dev/null 2>&1
  else say "open $1"; fi
}

# ------------------------------------------------------------------- start --

# wait_up NAME SECS: wait for the server to listen; record the port it really uses.
wait_up() {
  local secs=$2 i=0 ports
  load "$1"
  [ "$secs" -gt 0 ] || { say "started ${B}$NAME${R} → $(url_of) (not waiting)"; return 0; }
  while [ $i -lt $((secs * 2)) ]; do
    if ! running "$PID"; then
      say "serve: ${B}$NAME${R} exited. Last lines of its log:"
      tail -n 20 "$LOGS/$NAME.log" >&2
      return 1
    fi
    ports=$(listen_ports "$PID")
    if [ -n "$ports" ]; then
      case ",$ports," in
        *",$PORT,"*) ;;
        *) say "${D}it ignored port $PORT and listens on $ports${R}"; PORT=${ports%%,*}; save ;;
      esac
      say "${G}●${R} ${B}$NAME${R} → ${C}$(url_of)${R}  ${D}(serve logs $NAME)${R}"
      return 0
    fi
    sleep 0.5; i=$((i + 1))
  done
  say "${B}$NAME${R} is still starting (nothing listening after ${secs}s). Follow it with: serve logs $NAME -f"
}

launch() { # uses NAME DIR CMD PORT MODE
  local log=$LOGS/$NAME.log
  mkdir -p "$STATE/bin"
  printf '\n=== %s  %s  (port %s)\n' "$(date '+%Y-%m-%d %H:%M:%S')" "$CMD" "$PORT" >>"$log"
  # Its own process group (set -m), immune to the terminal closing (HUP ignored).
  set -m
  (
    trap '' HUP
    cd "$DIR" || exit 1
    export PORT SERVE_NAME=$NAME SERVE_BIN=$STATE/bin/$NAME
    exec bash -c "$CMD"
  ) </dev/null >>"$log" 2>&1 &
  PID=$!
  set +m
  STARTED=$(date +%s)
  save
}

choose() { # DIR WANTED_MODE ASK → sets MODE CMD
  local dir=$1 want=$2 ask=$3 opts n last
  opts=$(options "$dir")
  if [ -n "$want" ]; then
    # "build" means build, then preview, where there is no start script.
    [ "$want" = build ] && ! printf '%s\n' "$opts" | grep -q '^build' && printf '%s\n' "$opts" | grep -q '^preview' && want=preview
    CMD=$(printf '%s\n' "$opts" | awk -F '\t' -v m="$want" '$1 == m { print $2; exit }')
    [ -n "$CMD" ] || die "no '$want' here. $(pretty "$dir") can run: $(printf '%s\n' "$opts" | cut -f1 | sort -u | paste -sd' ' -)"
    MODE=$want
    return
  fi
  n=$(printf '%s\n' "$opts" | grep -c .)
  last=$(awk -F '\t' -v d="$dir" '$1 == d { m = $2 } END { print m }' "$STATE/choices" 2>/dev/null || true)
  local pick=1 i=1 line
  if [ -n "$last" ]; then
    i=1; while IFS= read -r line; do [ "${line%%$'\t'*}" = "$last" ] && pick=$i; i=$((i + 1)); done <<<"$opts"
  fi
  if [ "$n" -gt 1 ] && [ "$ask" = 1 ] && [ -r /dev/tty ] && [ -t 2 ]; then
    say "How should ${B}$(pretty "$dir")${R} run?"
    i=1
    while IFS=$'\t' read -r m c w; do
      printf '  %s%d%s  %-8s %s%s%s\n' "$B" "$i" "$R" "$m" "$c" "$D" "  — $w$R" >&2
      i=$((i + 1))
    done <<<"$opts"
    printf 'pick 1-%d (Enter = %d): ' "$n" "$pick" >&2
    local reply; read -r reply </dev/tty || exit 130
    reply=${reply:-$pick}
    [[ $reply =~ ^[0-9]+$ ]] && [ "$reply" -ge 1 ] && [ "$reply" -le "$n" ] || die "no option $reply"
    pick=$reply
  fi
  line=$(printf '%s\n' "$opts" | sed -n "${pick}p")
  MODE=${line%%$'\t'*}; line=${line#*$'\t'}; CMD=${line%%$'\t'*}
  { grep -v "^$dir	" "$STATE/choices" 2>/dev/null || true; printf '%s\t%s\n' "$dir" "$MODE"; } >"$STATE/choices.tmp"
  mv "$STATE/choices.tmp" "$STATE/choices"
}

cmd_start() { # MODE(or empty) args…
  local want=$1; shift
  local dir= port= name= ask=1 wait=60 fg=0 openit=0 dup=0 proxy= custom=()
  while [ $# -gt 0 ]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      -p|--port) port=${2:?}; shift ;; --port=*) port=${1#*=} ;;
      -n|--name) name=${2:?}; shift ;; --name=*) name=${1#*=} ;;
      -w|--wait) wait=${2:?}; shift ;; --wait=*) wait=${1#*=} ;;
      -y|--yes) ask=0 ;;
      -d|--dup|--duplicate) dup=1 ;;
      --fg) fg=1 ;;
      -o|--open) openit=1 ;;
      --proxy) proxy=${2:?}; shift ;; --proxy=*) proxy=${1#*=} ;;
      --) shift; custom=("$@"); break ;;
      -*) die "unknown option '$1' (see --help)" ;;
      *) [ -z "$dir" ] || die "one folder at a time (got '$dir' and '$1')"; dir=$1 ;;
    esac
    shift
  done
  [[ -z $port || $port =~ ^[0-9]+$ ]] || die "--port takes a number"
  [[ $wait =~ ^[0-9]+$ ]] || die "--wait takes seconds"
  dir=${dir:-.}
  [ -d "$dir" ] || die "no such folder: $dir"
  dir=$(cd "$dir" && pwd -P)

  if [ "$want" = run ]; then
    [ ${#custom[@]} -gt 0 ] || die "usage: serve run [DIR] -- COMMAND…  (\$PORT holds the port)"
    MODE=run; CMD=$(printf '%q ' "${custom[@]}"); CMD=${CMD% }
    # Let "$PORT" written in single quotes through.
    CMD=${CMD//\\\$PORT/\$PORT}
  else
    [ ${#custom[@]} -eq 0 ] || die "a command after -- only goes with: serve run"
    choose "$dir" "$want" "$ask"
  fi

  # Already running from this folder in this mode? Say so instead of starting a twin.
  local n
  for n in $(names); do
    local same; same=$(load "$n"; [ "$DIR" = "$dir" ] && running "$PID" && printf '%s\t%s\t%s' "$MODE" "$PORT" "$NAME") || true
    if [ -n "$same" ] && [ "${same%%$'\t'*}" = "$MODE" ] && [ -z "$name" ] && [ -z "$port" ] && [ "$fg" = 0 ] && [ "$dup" = 0 ]; then
      local p=${same#*$'\t'}; p=${p%%$'\t'*}
      [ -z "$proxy" ] || link_proxy "$n" "$proxy"
      local u; u=$(load "$n"; url_of)
      say "${B}$n${R} is already running here → ${C}$u${R}  ${D}(serve restart $n, or --dup for another copy)${R}"
      [ "$openit" = 0 ] || open_url "$u"
      return 0
    fi
  done

  local base; base=$(basename "$dir" | tr -c 'A-Za-z0-9._\n-' '-')
  if [ -z "$name" ]; then
    name=$base; local k=2
    while [ -f "$(inst_file "$name")" ] && (load "$name"; running "$PID"); do name=$base-$k; k=$((k + 1)); done
  elif [ -f "$(inst_file "$name")" ] && (load "$name"; running "$PID"); then
    die "'$name' is already running (serve stop $name first)"
  fi
  [[ $name =~ ^[A-Za-z0-9._-]+$ ]] || die "names can use letters, digits, . _ and - only"

  local pinned; pinned=$(awk -F '\t' -v d="$dir" -v m="$MODE" '$1 == d && $2 == m { p = $3 } END { print p }' "$STATE/ports" 2>/dev/null || true)
  if [ -n "$port" ]; then
    if port_taken "$port"; then die "port $port is already in use"; fi
    # Remember it: this folder and mode starts on this port from now on.
    { grep -v "^$dir	$MODE	" "$STATE/ports" 2>/dev/null || true; printf '%s\t%s\t%s\n' "$dir" "$MODE" "$port"; } >"$STATE/ports.tmp"
    mv "$STATE/ports.tmp" "$STATE/ports"
  elif [ -n "$pinned" ] && ! port_taken "$pinned"; then
    port=$pinned
  else
    [ -z "$pinned" ] || [ "$dup" = 1 ] || say "${D}port $pinned (set with -p) is in use; picking another${R}"
    # Same name as before: keep its old port if it is free.
    local old=; [ -f "$(inst_file "$name")" ] && old=$(load "$name"; echo "$PORT")
    if [ -n "$old" ] && [ "$old" -ge 10000 ] && ! port_taken "$old"; then port=$old; else port=$(free_port); fi
  fi

  # Same name as before keeps its proxy link.
  PROXY=; [ -f "$(inst_file "$name")" ] && PROXY=$(load "$name"; printf '%s' "${PROXY:-}")
  NAME=$name DIR=$dir PORT=$port
  say "${D}$(pretty "$DIR")${R}  ${B}$MODE${R}: $CMD  ${D}(port $PORT)${R}"
  if [ "$fg" = 1 ]; then
    mkdir -p "$STATE/bin"; cd "$DIR"; export PORT SERVE_NAME=$NAME SERVE_BIN=$STATE/bin/$NAME; exec bash -c "$CMD"
  fi
  launch
  [ -z "$proxy" ] || link_proxy "$NAME" "$proxy"
  wait_up "$NAME" "$wait" || exit 1
  [ "$openit" = 0 ] || { load "$NAME"; open_url "$(url_of)"; }
}

# ----------------------------------------------------------------- manage --

# resolve [NAME|PORT]: the named server, or the one started from here.
resolve() {
  local want=${1:-} n here
  if [ -n "$want" ]; then
    [ -f "$(inst_file "$want")" ] && { echo "$want"; return; }
    for n in $(names); do (load "$n"; [ "$PORT" = "$want" ]) && { echo "$n"; return; }; done
    # As Siri hears it: "PRM", "P R M", "My app." → prm, my-app
    local loose; loose=$(printf '%s' "$want" | tr 'A-Z' 'a-z' | tr -d ' .' )
    for n in $(names); do [ "$(printf '%s' "$n" | tr -d ' .-')" = "${loose//-/}" ] && { echo "$n"; return; }; done
    die "no server named '$want' (see: serve ls)"
  fi
  here=$(pwd -P)
  for n in $(names); do (load "$n"; [ "$DIR" = "$here" ]) && echo "$n"; done
  return 0
}

one() { # [NAME] → exactly one server
  local found; found=$(resolve "${1:-}")
  [ -n "$found" ] || die "no server started from here; name one (see: serve ls)"
  [ "$(printf '%s\n' "$found" | grep -c .)" -eq 1 ] || die "several servers started from here: $(printf '%s\n' "$found" | paste -sd' ' -)"
  echo "$found"
}

stop_one() {
  load "$1"
  if ! running "$PID"; then say "${D}$NAME was not running${R}"; return 0; fi
  kill -TERM -- "-$PID" 2>/dev/null || true
  local i=0
  while running "$PID" && [ $i -lt 20 ]; do sleep 0.25; i=$((i + 1)); done
  running "$PID" && kill -KILL -- "-$PID" 2>/dev/null || true
  say "stopped ${B}$NAME${R} (port $PORT)"
}

cmd_ls() {
  local list; list=$(names)
  [ -n "$list" ] || { say "no servers yet. Start one with: serve [dev|start|build|static] [DIR]"; return 0; }
  {
    printf 'h\tNAME\tURL\tSTATUS\tUPTIME\tMODE\tFOLDER\tCOMMAND\n'
    for n in $list; do
      (
        load "$n"
        if running "$PID"; then
          ports=$(listen_ports "$PID")
          if [ -z "$ports" ]; then st=starting; else st=running; [[ ",$ports," == *",$PORT,"* ]] || PORT=${ports%%,*}; fi
          printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$st" "$NAME" "$(url_of)" "$st" "$(uptime_of "$STARTED")" "$MODE" "$(pretty "$DIR")" "$CMD"
        else
          printf 'stopped\t%s\t%s\tstopped\t-\t%s\t%s\t%s\n' "$NAME" "${PROXY:--}" "$MODE" "$(pretty "$DIR")" "$CMD"
        fi
      )
    done
  } | awk -F '\t' -v B="$B" -v D="$D" -v G="$G" -v C="$C" -v R="$R" -v Y="${C:+$'\e[33m'}" '
    # Widths come from the plain text; colours are added only when printing.
    function cut(s, n, left) {
      if (length(s) <= n) return s
      return left ? "..." substr(s, length(s) - n + 4) : substr(s, 1, n - 3) "..."
    }
    {
      rows++; kind[rows] = $1
      for (i = 2; i <= NF; i++) {
        v = $i
        if (i == 7) v = cut(v, 40, 1)
        if (i == 8) v = cut(v, 50, 0)
        cell[rows, i] = v
        if (length(v) > w[i]) w[i] = length(v)
      }
      if (NF > nf) nf = NF
    }
    END {
      for (r = 1; r <= rows; r++) {
        line = ""
        for (i = 2; i <= nf; i++) {
          v = cell[r, i]; pad = ""; if (i < nf) for (j = length(v); j < w[i] + 3; j++) pad = pad " "
          k = kind[r]
          if (k == "h") v = B v R
          else if (k == "stopped") v = D v R
          else if (i == 2) v = C v R
          else if (i == 4) v = (k == "running" ? G : Y) v R
          else if (i == 7 || i == 8) v = D v R
          line = line v pad
        }
        sub(/ +$/, "", line); print line
      }
    }'
}

cmd_logs() {
  local follow=0 who=
  for a in "$@"; do case "$a" in -f|--follow) follow=1 ;; *) who=$a ;; esac; done
  local n; n=$(one "$who")
  [ -f "$LOGS/$n.log" ] || die "no log for $n yet"
  if [ "$follow" = 1 ]; then exec tail -n 50 -f "$LOGS/$n.log"; else tail -n 100 "$LOGS/$n.log"; fi
}

cmd_restart() {
  local n; n=$(one "${1:-}")
  stop_one "$n"
  load "$n"
  port_busy "$PORT" && PORT=$(free_port "$PORT")
  launch
  wait_up "$NAME" 60
}

case "${1:-}" in
  -h|--help|help) usage ;;
  ls|list|ps|status) cmd_ls ;;
  stop)
    shift
    if [ "${1:-}" = --all ] || [ "${1:-}" = -a ]; then for n in $(names); do stop_one "$n"; done; exit 0; fi
    found=$(resolve "${1:-}")
    [ -n "$found" ] || die "no server started from here; name one, or --all (see: serve ls)"
    for n in $found; do
      if [ -n "${1:-}" ] || (load "$n"; running "$PID"); then stop_one "$n"; fi
    done ;;
  restart) shift; cmd_restart "$@" ;;
  logs|log) shift; cmd_logs "$@" ;;
  open)
    shift; n=$(one "${1:-}"); load "$n"
    running "$PID" || die "$n is not running (serve restart $n)"
    open_url "$(url_of)" ;;
  rm|forget)
    shift; [ $# -gt 0 ] || die "usage: serve rm NAME…"
    for a in "$@"; do n=$(one "$a"); stop_one "$n" 2>/dev/null; unlink_proxy "$n"; rm -f "$(inst_file "$n")" "$LOGS/$n.log"; say "forgot $n"; done ;;
  prune)
    for n in $(names); do (load "$n"; running "$PID") || { unlink_proxy "$n"; rm -f "$(inst_file "$n")" "$LOGS/$n.log"; say "forgot $n"; }; done ;;
  detect)
    shift; d=${1:-.}; [ -d "$d" ] || die "no such folder: $d"; d=$(cd "$d" && pwd -P)
    say "$(pretty "$d") can run:"
    options "$d" | while IFS=$'\t' read -r m c w; do printf '  %s%-8s%s %s  %s— %s%s\n' "$B" "$m" "$R" "$c" "$D" "$w" "$R"; done ;;
  dev|start|build|preview|static|run) m=$1; shift; cmd_start "$m" "$@" ;;
  *) cmd_start "" "$@" ;;
esac
