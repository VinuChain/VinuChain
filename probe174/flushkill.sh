#!/usr/bin/env bash
# usage: flushkill.sh <opera> <opera that stalls inside a flush> <work dir> <fake key>
# Does a kill during start-up leave the databases dirty?
set -uo pipefail
set -m # background nodes must not start with SIGINT ignored
bin=$1 stallbin=$2 work=$3 key=$4
mkdir -p "$work"
here=$(cd "$(dirname "$0")" && pwd)
node=
args() { echo --fakenet 1/1 --datadir "$1" --db.preset ldb-1 --nodiscover --maxpeers 0 --port 0 --nat none --gcmode archive; }
rpc() { IPC="$d/opera.ipc" python3 "$here/rpc.py" "$@"; }
start() { # <log>
  "$bin" $(args "$d") >"$1" 2>&1 &
  node=$!
  for _ in $(seq 120); do
    rpc ping >/dev/null 2>&1 && return 0
    kill -0 "$node" 2>/dev/null || { node=; return 1; }
    sleep 1
  done
  return 1
}
stop() { kill -INT "$node"; for _ in $(seq 60); do kill -0 "$node" 2>/dev/null || break; sleep 1; done; kill -9 "$node" 2>/dev/null; wait "$node" 2>/dev/null; node=; }
check() { # <name>
  if start "$work/next.log"; then
    echo "PROBE $1: next start up, block $(rpc block)"
    stop; return 0
  fi
  echo "PROBE $1: next start FAILS: $(grep -E 'Fatal|dirty|heal|CRIT' "$work/next.log" | head -2 | cut -c1-260 | tr '\n' ' ')"
  [[ -n $node ]] && kill -9 "$node"; node=
  return 1
}
d=$work/base
mkdir -p "$d"
start "$work/build.log" || { echo "PROBE FAIL: first start"; tail -20 "$work/build.log"; exit 1; }
rpc build "$key" || { echo "PROBE FAIL: build"; exit 1; }
echo "PROBE chain built: block $(rpc block)"
stop
cp -a "$d" "$work/saved"

for sig in INT TERM; do
  d=$work/stall-$sig
  cp -a "$work/saved" "$d"
  touch "$work/stall-flag"
  PROBE_FLUSH_STALL="$work/stall-flag" "$stallbin" $(args "$d") >"$work/stall.log" 2>&1 &
  node=$!
  for _ in $(seq 600); do grep -q 'PROBE stalled in flush' "$work/stall.log" && break; sleep 0.2; done
  grep -q 'PROBE stalled in flush' "$work/stall.log" || { echo "PROBE FAIL: no flush at start"; tail -20 "$work/stall.log"; exit 1; }
  echo "PROBE $sig: the start is inside a flush, IPC answers: $(rpc ping >/dev/null 2>&1 && echo yes || echo no)"
  kill -$sig "$node"; wait "$node"; echo "PROBE $sig: exit $?, 'Got interrupt' $(grep -c 'Got interrupt' "$work/stall.log")"; node=
  check "$sig during a flush at start-up"
done

up=0 failed=0 handled=0
for i in $(seq 100); do
  d=$work/rand
  rm -rf "$d"; cp -a "$work/saved" "$d"
  after=$(python3 -c "import random; print(f'{random.uniform(0.05, 2.5):.3f}')")
  "$bin" $(args "$d") >"$work/rand.log" 2>&1 &
  node=$!
  sleep "$after"
  kill -INT "$node"
  for _ in $(seq 60); do kill -0 "$node" 2>/dev/null || break; sleep 1; done
  kill -9 "$node" 2>/dev/null; wait "$node" 2>/dev/null; node=
  grep -q 'Got interrupt' "$work/rand.log" && handled=$((handled+1))
  if check "kill $i after ${after}s" >"$work/check.txt"; then up=$((up+1)); else failed=$((failed+1)); cat "$work/check.txt"; fi
done
echo "PROBE random kills: 100, next start up $up, next start fails $failed, handled by the node $handled"
