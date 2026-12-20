#!/usr/bin/env bash
# Resize the Colima VM, with a saved base config you can always return to.
#
#   alm script examples/colima/colima.sh --as colima-power
#   colima-power default -m=10 -d=100 -v=4   # save the base config
#   colima-power set -m=5                    # temporarily resize
#   colima-power reset                       # back to the base config
#   colima-power                             # show current vs base
#
# alm:name: colima-power
# alm:os: darwin linux
# alm:needs: colima
# Completions for alm (tab-complete commands, flags and their values):
# alm:complete: status[Show current resources and the base config] default[Save or show the base config] set[Temporarily resize the VM] reset[Restart with the base config] --profile=[Colima profile] --dry-run[Print commands, change nothing] --help[Show help]
# alm:complete default: -m=[Memory in GiB] -d=[Disk in GiB] -v=[vCPUs]
# alm:complete set: -m=[Memory in GiB] -d=[Disk in GiB (can only grow)] -v=[vCPUs]
# alm:complete -m: 2 4 6 8 10 12 16 24 32
# alm:complete -v: 1 2 4 6 8 10 12
# alm:complete -d: 60 100 150 200 300
# alm:complete --profile: @cmd colima list 2>/dev/null | awk 'NR > 1 { print $1 }'
set -euo pipefail

PROFILE=default
DRY_RUN=${COLIMA_POWER_DRY_RUN:-}
# alm gives every script its own folder; fall back to ~/.config when run directly.
CONF_DIR="${ALM_SCRIPT_HOME:-${XDG_CONFIG_HOME:-$HOME/.config}/colima-power}"

usage() {
  cat <<'EOF'
usage: colima-power [status]
       colima-power default [-m=GiB] [-d=GiB] [-v=CPUS]   save (or show) the base config
       colima-power set     [-m=GiB] [-d=GiB] [-v=CPUS]   resize now, keep the base config
       colima-power reset                                restart with the base config

options: --profile=NAME (default: default)   --dry-run   -h, --help
flags also work as "-m 10" or "--memory=10" (--disk, --cpus)
EOF
}

die() { echo "colima-power: $*" >&2; exit 1; }
run() {
  if [ -n "$DRY_RUN" ]; then echo "+ $*"; else "$@"; fi
}

# --- parse: global options anywhere, one command, resource flags -----------
CMD=""
MEM="" DISK="" CPU=""
need_num() { [[ $2 =~ ^[0-9]+$ ]] || die "$1 needs a whole number, got '$2'"; }
while [ $# -gt 0 ]; do
  arg=$1; shift
  case "$arg" in
    -h|--help) usage; exit 0 ;;
    --dry-run|-n) DRY_RUN=1 ;;
    --profile=*|-p=*) PROFILE=${arg#*=} ;;
    --profile|-p) PROFILE=${1:?--profile needs a name}; shift ;;
    -m=*|--memory=*) MEM=${arg#*=} ;;
    -d=*|--disk=*)   DISK=${arg#*=} ;;
    -v=*|--cpus=*)   CPU=${arg#*=} ;;
    -m|--memory) MEM=${1:-}; shift ;;
    -d|--disk)   DISK=${1:-}; shift ;;
    -v|--cpus)   CPU=${1:-}; shift ;;
    -*) die "unknown option '$arg' (see --help)" ;;
    *) [ -z "$CMD" ] || die "unexpected argument '$arg'"; CMD=$arg ;;
  esac
done
[ -z "$MEM" ] || need_num memory "$MEM"
[ -z "$DISK" ] || need_num disk "$DISK"
[ -z "$CPU" ] || need_num cpus "$CPU"

command -v colima >/dev/null || die "colima is not installed (brew install colima)"
CONF="$CONF_DIR/$PROFILE.conf"

# --- state ------------------------------------------------------------------
# `colima list` columns: PROFILE STATUS ARCH CPUS MEMORY DISK RUNTIME ADDRESS
current() {
  colima list 2>/dev/null | awk -v p="$PROFILE" '$1 == p {
    gsub(/GiB/, "", $5); gsub(/GiB/, "", $6); print $2, $4, $5, $6 }'
}
read_base() {
  BASE_CPU="" BASE_MEM="" BASE_DISK=""
  # shellcheck disable=SC1090
  [ -f "$CONF" ] && . "$CONF"
  return 0
}

apply() { # cpu mem disk
  local cpu=$1 mem=$2 disk=$3 status cur_cpu cur_mem cur_disk
  read -r status cur_cpu cur_mem cur_disk <<<"$(current)" || true
  if [ -n "${cur_disk:-}" ] && [ -n "$disk" ] && [ "$disk" -lt "${cur_disk%%.*}" ]; then
    echo "note: Colima disks can only grow; keeping ${cur_disk}GiB" >&2
    disk=${cur_disk%%.*}
  fi
  local args=(--cpu "$cpu" --memory "$mem")
  [ -n "$disk" ] && args+=(--disk "$disk")
  echo "→ $PROFILE: ${cpu} CPUs, ${mem}GiB memory${disk:+, ${disk}GiB disk}"
  if [ "${status:-}" = "Running" ]; then
    run colima stop --profile "$PROFILE"
  fi
  run colima start --profile "$PROFILE" "${args[@]}"
}

# --- commands ---------------------------------------------------------------
case "${CMD:-status}" in
  status)
    read_base
    read -r status cur_cpu cur_mem cur_disk <<<"$(current)" || true
    if [ -n "${status:-}" ]; then
      echo "now:  ${status}, ${cur_cpu} CPUs, ${cur_mem}GiB memory, ${cur_disk}GiB disk"
    else
      echo "now:  profile '$PROFILE' not found (colima start --profile $PROFILE)"
    fi
    if [ -n "$BASE_MEM$BASE_CPU$BASE_DISK" ]; then
      echo "base: ${BASE_CPU:-?} CPUs, ${BASE_MEM:-?}GiB memory, ${BASE_DISK:-?}GiB disk  ($CONF)"
    else
      echo "base: not set (colima-power default -m=8 -v=4 -d=100)"
    fi
    ;;
  default)
    read_base
    if [ -z "$MEM$DISK$CPU" ]; then
      [ -f "$CONF" ] || die "no base config yet: colima-power default -m=8 -v=4 -d=100"
      cat "$CONF"
      exit 0
    fi
    BASE_MEM=${MEM:-$BASE_MEM} BASE_DISK=${DISK:-$BASE_DISK} BASE_CPU=${CPU:-$BASE_CPU}
    if [ -n "$DRY_RUN" ]; then
      echo "+ write $CONF: BASE_CPU=$BASE_CPU BASE_MEM=$BASE_MEM BASE_DISK=$BASE_DISK"
    else
      mkdir -p "$CONF_DIR"
      printf 'BASE_CPU=%s\nBASE_MEM=%s\nBASE_DISK=%s\n' "$BASE_CPU" "$BASE_MEM" "$BASE_DISK" > "$CONF"
    fi
    echo "saved base for $PROFILE: ${BASE_CPU:-?} CPUs, ${BASE_MEM:-?}GiB memory, ${BASE_DISK:-?}GiB disk"
    echo "apply it any time with: colima-power reset"
    ;;
  set)
    [ -n "$MEM$DISK$CPU" ] || die "set needs at least one of -m=GiB -d=GiB -v=CPUS"
    read -r _ cur_cpu cur_mem cur_disk <<<"$(current)" || true
    read_base
    cur_mem=${cur_mem:-}; cur_mem=${cur_mem%%.*}
    apply "${CPU:-${cur_cpu:-${BASE_CPU:-2}}}" "${MEM:-${cur_mem:-${BASE_MEM:-2}}}" "${DISK:-}"
    ;;
  reset)
    read_base
    [ -n "$BASE_MEM$BASE_CPU" ] || die "no base config yet: colima-power default -m=8 -v=4 -d=100"
    apply "${BASE_CPU:-2}" "${BASE_MEM:-2}" "${BASE_DISK:-}"
    ;;
  *) die "unknown command '$CMD' (status, default, set, reset)" ;;
esac
