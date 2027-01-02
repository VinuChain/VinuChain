#!/usr/bin/env bash
# usage: diskfull.sh <opera that builds the state> <preset> <work dir> <fake key> <opera under test>
set -uo pipefail
set -m # background nodes must not start with SIGINT ignored (#181)
bin=$1 preset=$2 work=$3 key=$4
d=$work/data
mkdir -p "$d"
flags=(--fakenet 1/1 --datadir "$d" --db.preset "$preset" --nodiscover --maxpeers 0 --port 0 --nat none)
node=
fail() { echo "PROBE FAIL: $*"; for f in "$work"/*.log; do echo "== $f"; grep -v "backtrace parse" "$f" | tail -n 15; done; [[ -n $node ]] && kill -9 "$node"; exit 1; }
start() {
  "$bin" "${flags[@]}" --gcmode archive >"$work/$1.log" 2>&1 &
  node=$!
  for _ in $(seq 120); do
    rpc ping >/dev/null 2>&1 && return 0
    kill -0 "$node" 2>/dev/null || { node=; return 1; }
    sleep 1
  done
  return 1
}
stop() {
  kill -INT "$node"
  for _ in $(seq 120); do kill -0 "$node" 2>/dev/null || break; sleep 1; done
  if kill -0 "$node" 2>/dev/null; then
    echo "PROBE $preset HANG: node still running 120s after SIGINT"
    kill -QUIT "$node"; sleep 5
    for f in "$work"/*.log; do grep -q '^goroutine ' "$f" && { echo "== $f"; grep -A14 '^goroutine ' "$f" | head -400; }; done
    kill -9 "$node" 2>/dev/null; node=; exit 1
  fi
  wait "$node"; local s=$?; node=; return $s
}
rpc() { IPC="$d/opera.ipc" python3 "$(dirname "$0")/rpc.py" "$@"; }
state() { rpc state; }
traverse() { echo "PROBE $preset $1: traverse-state starting"; timeout -s QUIT 180 "$bin" --datadir "$d" --db.preset "$preset" snapshot traverse-state >"$work/$1.log" 2>&1; local s=$?; [[ $s == 124 ]] && grep -A14 "^goroutine " "$work/$1.log" | head -400; echo "PROBE $preset $1: traverse-state exit $s: $(grep -E 'State is complete|Fatal|ERROR|rror' "$work/$1.log" | head -3 | cut -c1-200 | tr '\n' ' ')"; return $s; }
prune() { "$bin" --datadir "$d" --db.preset "$preset" snapshot prune-state --bloomfilter.size 256; }

start build || fail "first start"
rpc build "$key" || fail "build state"
before=$(state)
echo "PROBE $preset built: block $(rpc block), balance sum $before"
[[ $before =~ ^[0-9] && $before != 0 ]] || fail "no state"
stop || fail "stop after build"
traverse before || fail "head state before prune"
if [[ -n ${TMPLINK:-} ]]; then
  mkdir -p "$d/chaindata/prune-tmp"; rm -rf "$d/tmp"; ln -s chaindata/prune-tmp "$d/tmp"
  echo "PROBE $preset tmp is a link into chaindata"
fi

under=$5
echo "PROBE state: datadir $(du -sk "$d" | cut -f1) KiB"
cp -a "$d" "$work/base"
check() { # <datadir> <name>
  local d=$1
  traverse "$2-state"
  flags=(--fakenet 1/1 --datadir "$d" --db.preset "$preset" --nodiscover --maxpeers 0 --port 0 --nat none)
  if start "$2-start"; then
    echo "PROBE $2: node starts, balance sum $([[ $(state) == "$before" ]] && echo unchanged || echo CHANGED)"
    stop
  else
    echo "PROBE $2: node does NOT start: $(grep -E 'Fatal|CRIT|rror|missing' "$work/$2-start.log" | head -3 | cut -c1-200 | tr '\n' ' ')"
    grep -v backtrace "$work/$2-start.log" | tail -n 4 | cut -c1-300 | sed "s/^/PROBE $2: log: /"
    echo "PROBE $2: node alive: ${node:+yes}"; [[ -n $node ]] && kill -9 "$node"
  fi
}
run() { # <datadir> <name> <mode flag>
  timeout 300 "$under" --datadir "$1" --db.preset "$preset" snapshot prune-state --bloomfilter.size 256 $3 >"$work/$2.log" 2>&1
  local s=$?
  echo "PROBE $2: exit $s, reports success: $(grep -c 'State pruning successful' "$work/$2.log"), $(grep -E 'Failed to|Fatal|CRIT|ERROR|no space' "$work/$2.log" | head -3 | cut -c1-260 | tr '\n' ' ')"
}
# The disk of <datadir>/tmp is full while the exact set is written.
for size in 16k 32k 64k 128k 256k 64m; do
  c=$work/tmp-$size
  cp -a "$work/base" "$c"; mkdir -p "$c/tmp"
  sudo mount -t tmpfs -o size=$size,mode=700,uid=$(id -u),gid=$(id -g) tmpfs "$c/tmp"
  run "$c" "exact, tmp disk of $size" --prune.exact
  sudo umount "$c/tmp"
  check "$c" "exact, tmp disk of $size"
done
# The disk of the whole datadir is nearly full.
for slack in 16 128 1024 8192; do
  for mode in --prune.exact ""; do
    name="${mode:-bloom}, datadir disk with ${slack} KiB free"; name=${name#--prune.}
    c=$work/all-$slack${mode:+-exact}
    mkdir -p "$c"
    sudo mount -t tmpfs -o size=256m,mode=700,uid=$(id -u),gid=$(id -g) tmpfs "$c"
    cp -a "$work/base/." "$c/"
    used=$(df -k --output=used "$c" | tail -1)
    sudo mount -o remount,size=$((used + slack))k "$c"
    run "$c" "$name" "$mode"
    sudo mount -o remount,size=256m "$c"
    # Check on the normal disk: the node shuts itself down under 8192 MiB free.
    cp -a "$c" "$c-check"
    sudo umount "$c"
    check "$c-check" "$name"
  done
done
