#!/usr/bin/env bash
# usage: sigint.sh <opera binary> <work dir> <signal>
# A signal with default handling (as under systemd), sent while the node starts.
set -uo pipefail
bin=$1 work=$2 sig=$3
d=$work/data
mkdir -p "$d"
rpc() { IPC="$d/opera.ipc" python3 "$(dirname "$0")/rpc.py" "$@"; }
node=
run() { env --default-signal=INT,TERM "$bin" --fakenet 1/1 --datadir "$d" --db.preset ldb-1 --nodiscover --maxpeers 0 --port 0 --nat none >"$work/$1.log" 2>&1 & node=$!; }
up() { for _ in $(seq 600); do rpc ping >/dev/null 2>&1 && return 0; kill -0 "$node" 2>/dev/null || return 1; sleep 0.1; done; return 1; }
run first; up; sleep 20; kill -INT "$node"; wait "$node"
for i in 1 2 3 4 5; do
  run "s$i"; sleep 0.7; kill -"$sig" "$node"; wait "$node"; s=$?
  echo "PROBE $sig 0.7s after process start, try $i: exit $s, 'Got interrupt' $(grep -c 'Got interrupt' "$work/s$i.log"), 'Stopping' $(grep -ciE 'stopping|shutting down' "$work/s$i.log"), log lines $(wc -l <"$work/s$i.log")"
  run "n$i"
  if up; then echo "PROBE next start: up"; sleep 5; kill -INT "$node"; wait "$node"; else echo "PROBE next start FAILED: $(grep -E 'Fatal|dirty|CRIT' "$work/n$i.log" | head -2 | cut -c1-250)"; kill -9 "$node" 2>/dev/null; fi
done
