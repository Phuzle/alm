#!/bin/sh
# Runs the examples/ scripts through alm against stand-in tools, so the
# documented flows keep working. Requires `alm` on PATH, plus bash and zsh.
set -eu

root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export ALM_FILE="$tmp/alm/aliases.json" XDG_CONFIG_HOME="$tmp/config" ALM_WRAPPED=1
fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; [ $# -lt 2 ] || printf '%s\n' "$2" | sed 's/^/     /'; fail=1; }
expect() { # name, want, got
  if [ "$3" = "$2" ]; then ok "$1"; else bad "$1" "want: $2
got:  $3"; fi
}

# --- stand-in colima: keeps VM state in a file and logs start/stop ---------
mkdir -p "$tmp/bin"
cat > "$tmp/bin/colima" <<'EOF'
#!/bin/sh
state="$FAKE_COLIMA/state"; [ -f "$state" ] || echo "Running 2 4 60" > "$state"
read -r st cpu mem disk < "$state"
case "$1" in
  list)
    echo "PROFILE    STATUS     ARCH       CPUS    MEMORY    DISK      RUNTIME    ADDRESS"
    echo "default    $st    aarch64    $cpu       ${mem}GiB      ${disk}GiB     docker"
    echo "work       Stopped    aarch64    2       2GiB      60GiB     docker" ;;
  stop) echo "Stopped $cpu $mem $disk" > "$state"; echo "stop" >> "$FAKE_COLIMA/log" ;;
  start)
    shift
    while [ $# -gt 0 ]; do
      case "$1" in --cpu) cpu=$2;; --memory) mem=$2;; --disk) disk=$2;; esac; shift
    done
    echo "Running $cpu $mem $disk" > "$state"; echo "start $cpu $mem $disk" >> "$FAKE_COLIMA/log" ;;
esac
EOF
chmod +x "$tmp/bin/colima"
export PATH="$tmp/bin:$PATH" FAKE_COLIMA="$tmp"

# --- the documented flow -------------------------------------------------------
alm script "$root/examples/colima/colima.sh" --as colima-power >/dev/null
expect "saved as colima-power" "alm run colima-power" "$(alm ls --json | grep -c '"name": "colima-power"' | sed 's/1/alm run colima-power/')"

alm run colima-power default -m=10 -d=100 -v=4 >/dev/null
expect "default saves the base in ALM_SCRIPT_HOME" "BASE_CPU=4 BASE_MEM=10 BASE_DISK=100" "$(tr '\n' ' ' < "$tmp/alm/colima-power/default.conf" | sed 's/ $//')"
expect "show --home" "$tmp/alm/colima-power" "$(alm show --home colima-power)"
[ ! -f "$tmp/log" ] && ok "default does not restart the VM" || bad "default restarted the VM"

alm run colima-power set -m=5 >/dev/null
expect "set resizes now" "stop|start 2 5 60|" "$(tr '\n' '|' < "$tmp/log")"

alm run colima-power reset >/dev/null
expect "reset applies the base" "start 4 10 100" "$(tail -n 1 "$tmp/log")"
expect "status shows now and base" "now:  Running, 4 CPUs, 10GiB memory, 100GiB disk" "$(alm run colima-power | head -n 1)"

alm run colima-power set -d=50 >/dev/null 2>&1
expect "disk never shrinks" "start 4 10 100" "$(tail -n 1 "$tmp/log")"

# a second name for the same script, as in `alm sh colima -a colima-power`
alm sh colima-power -a cpw >/dev/null
expect "second name runs the script" "now:  Running, 4 CPUs, 10GiB memory, 100GiB disk" "$(alm run cpw status | head -n 1)"
alm rename colima-power cp2 >/dev/null
expect "rename keeps the script's folder" "base: 4 CPUs, 10GiB memory, 100GiB disk  ($tmp/alm/colima-power/default.conf)" "$(alm run cp2 | tail -n 1)"
expect "rename updates names that point at it" "now:  Running, 4 CPUs, 10GiB memory, 100GiB disk" "$(alm run cpw | head -n 1)"
alm rename cp2 colima-power >/dev/null

# `# alm:cwd: home` runs a script inside its own folder
printf '#!/bin/sh\n# alm:cwd: home\necho "$PWD|$ALM_CALLER_PWD"\n' | alm script whereami >/dev/null
out=$(cd "$tmp" && alm run whereami)
home=$(cd "$tmp/alm/whereami" && pwd -P)
expect "alm:cwd home runs in ALM_SCRIPT_HOME" "$home|$(cd "$tmp" && pwd -P)" "$(cd "${out%%|*}" && pwd -P)|$(cd "${out#*|}" && pwd -P)"

# --- completions -----------------------------------------------------------
c() { alm __complete script plain "$@" | tr '\n' ' ' | sed 's/ $//'; }
expect "commands" "status default set reset" "$(c colima-power '')"
expect "global flags" "--profile= --dry-run --help" "$(c colima-power --)"
expect "set flags" "-m= -d= -v= --profile= --dry-run --help" "$(c colima-power - set)"
expect "-m= values" "-m=2 -m=4 -m=6 -m=8 -m=10 -m=12 -m=16 -m=24 -m=32" "$(c colima-power -m= set)"
expect "-v value (spaced)" "1 2 4 6 8 10 12" "$(c colima-power '' set -v)"
expect "--profile= from colima list" "--profile=default --profile=work" "$(c colima-power --profile=)"
expect "second name completes too" "status default set reset" "$(c cpw '')"

# zsh: the alias itself completes, through alias expansion
if command -v zsh >/dev/null; then
  out=$(zsh -f -c "
    autoload -Uz compinit && compinit -u -d $tmp/zcd
    eval \"\$(alm init zsh)\"
    print -r -- \"\${_comps[colima-power]:-unset} \${_comps[cpw]:-unset}\"
    alias colima-power")
  expect "zsh registers both names" "_alm_script_alias _alm_script_alias
colima-power='alm run colima-power'" "$out"
fi

# --- dbstudio: completions and argument handling (stand-in docker) --------
cat > "$tmp/bin/docker" <<'EOF'
#!/bin/sh
case "$1 $2" in
  "ps --format"*) printf 'shop-db-1\tpostgres:17\ndbstudio-gateway\tghcr.io/drizzle-team/gateway\n' ;;
  "network ls"*) printf 'bridge\tnetwork\nshop_default\tnetwork\ndbstudio\tnetwork\n' ;;
esac
EOF
chmod +x "$tmp/bin/docker"
alm script "$root/examples/dbstudio/dbstudio.sh" >/dev/null
expect "dbstudio commands" "up down join leave auto dbs status logs open" "$(c dbstudio '')"
expect "join offers containers and networks" "shop-db-1 shop_default" "$(c dbstudio '' join)"
expect "join flags" "--all --host= --help" "$(c dbstudio - join)"
expect "auto values" "on off" "$(c dbstudio '' auto)"
expect "dbstudio --help" "dbstudio — Drizzle Gateway (multi-database Drizzle Studio) at https://studio.db" "$(alm run dbstudio --help | head -n 1)"
expect "join needs a name" "dbstudio: usage: dbstudio join <container|network…> | --all" "$(alm run dbstudio join 2>&1)"

# --- ff: find by part of a name, then cd / print the path -----------------
mkdir -p "$tmp/tree"
tree=$(cd "$tmp/tree" && pwd -P) # ff prints real paths (macOS's $TMPDIR is a symlink)
deep="$tree/aaaa/vvvv/oooo/cccc/dddd"
mkdir -p "$deep" "$tmp/tree/other/bbb" "$tmp/tree/proj/node_modules/x"
touch "$deep/bbb.zip" "$tmp/tree/other/bbbx.txt" "$tmp/tree/proj/node_modules/x/bbb.zip"
alm script "$root/examples/ff/ff.sh" >/dev/null
ff() { alm run ff "$@" --in "$tmp/tree" 2>&1; }
names() { sed "s|$tree/||"; }
expect "ff commands" "cd path open edit ls" "$(c ff '')"
expect "ff ranks the exact name first" "other/bbb/ other/bbbx.txt aaaa/vvvv/oooo/cccc/dddd/bbb.zip" "$(ff bbb | names | tr '\n' ' ' | sed 's/ $//')"
expect "ff skips node_modules" "$deep/bbb.zip" "$(ff path bbb.zip)"
expect "ff --all searches node_modules" "2" "$(ff -a bbb.zip | wc -l | tr -d ' ')"
expect "ff narrows by path words" "$deep/bbb.zip" "$(ff path ddd bbb)"
expect "ff globs" "dddd/bbb.zip" "$(ff '*.zip' | sed 's|.*/oooo/cccc/||')"
expect "ff -d" "other/bbb/" "$(ff -d bbb | names)"
: > "$tmp/cdfile"
ALM_CD_FILE="$tmp/cdfile" alm run ff cd --in "$tmp/tree" ccc bbb.zip 2>/dev/null
expect "ff cd writes the folder to \$ALM_CD_FILE" "$deep" "$(cat "$tmp/cdfile")"
expect "ff with several matches and no terminal" "ff: 3 matches; add a word to narrow it down, or use --first" "$(ff path bbb </dev/null)"

# --- copypath: copy paths in ~/ form, shell-quoted when needed -------------
mkdir -p "$tmp/home/Downloads/my dir"
home=$(cd "$tmp/home" && pwd)
touch "$home/Downloads/data.csv" "$home/Downloads/it's here.txt" "$home/Downloads/my dir/a b.md"
alm script "$root/examples/copypath/copypath.sh" >/dev/null
cp_() { (cd "$home/Downloads" && HOME="$home" alm run copypath --print "$@" 2>&1); }
expect "copypath commands" "install uninstall toolbar status @files" "$(c copypath '')"
expect "copypath install flags" "--key=^~@c --key=none" "$(c copypath - install | cut -d' ' -f1-2)"
expect "copypath ~ form" "~/Downloads/data.csv" "$(cp_ data.csv)"
expect "copypath --full" "$home/Downloads/data.csv" "$(cp_ --full data.csv)"
expect "copypath quotes spaces" "~/'Downloads/my dir/a b.md'" "$(cp_ 'my dir/a b.md')"
expect "copypath quotes apostrophes" "~/'Downloads/it'\''s here.txt'" "$(cp_ "it's here.txt")"
expect "copypath --raw" "~/Downloads/it's here.txt" "$(cp_ --raw "it's here.txt")"
expect "copypath output pastes into a shell" "$home/Downloads/it's here.txt" "$(cd / && HOME="$home" sh -c "ls -d $(cp_ "it's here.txt")")"
expect "copypath folder, trailing slash" "~/'Downloads/my dir'" "$(cp_ 'my dir/')"
expect "copypath home itself" "~" "$(cp_ ..)"
expect "copypath outside home" "/" "$(cp_ /)"
expect "copypath resolves .." "~/Downloads/data.csv" "$(cp_ '../Downloads/./data.csv')"
expect "copypath --cd uses a file's folder" "cd ~/'Downloads/my dir'" "$(cp_ --cd 'my dir/a b.md')"
expect "copypath --line" "~/Downloads/data.csv ~/'Downloads/my dir'" "$(cp_ --line data.csv 'my dir')"
expect "copypath one per line" "2" "$(cp_ data.csv 'my dir' | wc -l | tr -d ' ')"
expect "copypath --json" "[\"$home/Downloads/data.csv\",\"$home/Downloads/it's here.txt\"]" "$(cp_ --json data.csv "it's here.txt")"
expect "copypath missing file" "copypath: no such file or folder: nope" "$(cp_ nope)"
expect "copypath unknown option" "copypath: unknown option '--bogus' (see --help)" "$(cp_ --bogus)"

# --- alm serve: detect how to run a folder, then run it in the background --
export ALM_SERVE_DATA="$tmp/serve-data"
proj="$tmp/proj-vite"; mkdir -p "$proj" "$tmp/proj-next" "$tmp/proj-go" "$tmp/proj-site/dist" "$tmp/proj-api"
echo '{"scripts":{"dev":"vite","build":"vite build","preview":"vite preview"}}' > "$proj/package.json"; touch "$proj/bun.lock"
echo '{"scripts":{"dev":"next dev","build":"next build","start":"next start"}}' > "$tmp/proj-next/package.json"; echo '{}' > "$tmp/proj-next/package-lock.json"
printf 'module x\n' > "$tmp/proj-go/go.mod"
echo '<h1>hi</h1>' > "$tmp/proj-site/dist/index.html"
printf 'fastapi\n' > "$tmp/proj-api/requirements.txt"; echo 'app = None' > "$tmp/proj-api/main.py"
detect() { alm serve detect "$1" 2>&1 | grep -v '^  install '; }
modes() { detect "$1" | awk 'NR > 1 { printf "%s=%s|", $1, $2 " " $3 " " $4 }'; }
expect "serve commands" "dev start build preview static docker compose run detect ls stop restart logs open url cd pull rm prune" "$(alm __complete serve plain | grep -v / | tr '\n' ' ' | sed 's/ $//')"
expect "serve: vite gets --port" "dev=bun run dev|preview=bun run build|" "$(modes "$proj")"
expect "serve: vite port flag" "bun run dev --port \$PORT --strictPort" "$(detect "$proj" | sed -n 's/^ *dev *\(.*\)  —.*/\1/p')"
expect "serve: next with npm" "npm run dev -- -p \$PORT" "$(detect "$tmp/proj-next" | sed -n 's/^ *dev *\(.*\)  —.*/\1/p')"
expect "serve: go" "dev=go run .|build=go build -o|" "$(modes "$tmp/proj-go")"
expect "serve: a built site" "static" "$(detect "$tmp/proj-site" | awk 'NR == 2 { print $1 }')"
expect "serve: fastapi" "uvicorn main:app --reload --port \$PORT" "$(detect "$tmp/proj-api" | grep -o 'uvicorn main:app --reload --port \$PORT')"
expect "serve: unknown mode" "alm: no 'start' here. $proj can run: dev preview" "$(alm serve start "$proj" -y 2>&1 | sed "s|$(cd "$proj" && pwd -P)|$proj|")"
if command -v python3 >/dev/null && command -v lsof >/dev/null; then
  alm serve run "$tmp/proj-site" -n web -p 39123 -- python3 -m http.server '$PORT' --bind 127.0.0.1 >/dev/null 2>&1
  expect "serve run: listens in the background" "web running" "$(alm serve ls -a 2>/dev/null | awk '$1 == "web" { print $1, $3 }')"
  expect "serve url" "http://localhost:39123" "$(alm serve url web)"
  alm serve stop web >/dev/null 2>&1
  expect "serve stop" "web stopped" "$(alm serve ls -a 2>/dev/null | awk '$1 == "web" { print $1, $3 }')"
fi
if command -v git >/dev/null && command -v python3 >/dev/null; then
  repo="$tmp/repo"; mkdir -p "$repo/dist"; echo v1 > "$repo/dist/index.html"
  (cd "$repo" && git init -q -b main && git add -A && git -c user.name=t -c user.email=t@t commit -qm one && git tag v1 \
    && echo v2 > dist/index.html && git -c user.name=t -c user.email=t@t commit -qam two)
  alm serve run "file://$repo@v1" -y -p 39124 -- python3 -m http.server '$PORT' --bind 127.0.0.1 -d dist >/dev/null 2>&1
  expect "serve a repo at a tag" "v1" "$(curl -s localhost:39124/)"
  expect "serve ls shows the repo and ref" '"source": "file://'"$repo"'@v1",' "$(alm serve ls --json | grep '"source": "file' | sed 's/^ *//')"
  alm serve rm repo --purge >/dev/null 2>&1
  expect "serve rm --purge deletes the checkout" "" "$(ls "$ALM_SERVE_DATA/checkouts" 2>/dev/null)"
fi

# --- alm install: pick examples from a folder (or the repo tarball) --------
ex="$tmp/install-examples"; mkdir -p "$ex/hello" "$ex/other"
cat > "$ex/hello/hello.sh" <<'EOF'
#!/bin/sh
# hello — say hello, and set itself up once
# alm:name: hi
# alm:setup: setup --quiet
# alm:needs: not-a-real-command-xyz
# alm:complete: setup greet
case "$1" in
  setup) echo "set up $2" > "$ALM_SCRIPT_HOME/done" ;;
  *) echo "hello ${1:-world}" ;;
esac
EOF
printf '#!/bin/sh\n# other: never this OS\n# alm:os: plan9\necho no\n' > "$ex/other/other.sh"
expect "install --list" "hello hi - Say hello, and set itself up once" \
  "$(alm install --from "$ex" --list | awk 'NR == 2 { $1 = $1; print }')"
out=$(alm install --from "$ex" hello 2>&1)
expect "install runs setup" "set up --quiet" "$(cat "$tmp/alm/hi/done" 2>&1)"
case "$out" in *"needs not-a-real-command-xyz"*) ok "install warns about missing tools" ;; *) bad "install warns about missing tools" "$out" ;; esac
expect "installed under alm:name" "hello you" "$(alm run hi you)"
expect "install again is a no-op" "= hi is up to date" "$(alm install --from "$ex" hello 2>&1)"
expect "wrong-OS example is refused" "alm: other is plan9 only (use --force to install it anyway)" "$(alm install --from "$ex" other 2>&1)"
expect "no terminal, no names: lists and asks for names" "1" "$(alm install --from "$ex" </dev/null >/dev/null 2>&1 && echo 0 || echo $?)"

exit $fail
