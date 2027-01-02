#!/usr/bin/env bash
# usage: interrupt.sh <opera binary> <preset> <work dir> <fake key hex>
set -uo pipefail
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

PRUNE_PROBE_BATCH=200 "$bin" --datadir "$d" --db.preset "$preset" snapshot prune-state --bloomfilter.size 256 >"$work/killed.log" 2>&1 &
p=$!
for _ in $(seq 600); do
  [[ $(grep -c 'PROBE deleted batch' "$work/killed.log") -ge 3 ]] && break
  kill -0 $p 2>/dev/null || break
  sleep 0.5
done
kill -0 $p 2>/dev/null || fail "prune-state ended before it could be killed"
kill -9 $p
wait $p
echo "PROBE $preset killed after $(grep -c 'PROBE deleted batch' "$work/killed.log") delete batches; tmp holds: $(ls -A "$d/tmp" 2>/dev/null | tr '\n' ' ')"
cp -a "$d" "$work/after-kill"
[[ -n ${NEWBIN:-} ]] && bin=$NEWBIN && echo "PROBE $preset the new binary takes over"

# Keeping the genesis state after an interrupted prune that was deleting it.
keep() {
  "$bin" --datadir "$1" --db.preset "$preset" snapshot prune-state --bloomfilter.size 256 --prune.genesis=false >"$work/$2.log" 2>&1
  echo "PROBE $preset $2: prune-state --prune.genesis=false exit $? deleted=$(grep -c 'Pruned state data' "$work/$2.log") $(grep -E 'Excluding genesis|State pruning successful|Failed to prune|Fatal' "$work/$2.log" | cut -c1-330 | tr '\n' ' ')"
}
cp -a "$work/after-kill" "$work/keep"
keep "$work/keep" keep-after-kill
( d=$work/keep; traverse keep-after-kill-state )

# Without a node start in between, as an operator can also do it.
cp -a "$work/after-kill" "$work/direct"
(
  d=$work/direct
  flags=(--fakenet 1/1 --datadir "$d" --db.preset "$preset" --nodiscover --maxpeers 0 --port 0 --nat none)
  timeout 300 "$bin" --datadir "$d" --db.preset "$preset" snapshot prune-state --bloomfilter.size 256 >"$work/direct.log" 2>&1
  echo "PROBE $preset prune-state again with no start between: exit $? $(grep -E 'State pruning successful|Failed to prune|Fatal' "$work/direct.log" | cut -c1-200 | tr '\n' ' ')"
  traverse direct
  if start direct-start; then
    echo "PROBE $preset start after that: ok, balance sum $([[ $(state) == "$before" ]] && echo unchanged || echo CHANGED)"
    stop
  else
    echo "PROBE $preset start after that: FAILED"
  fi
)

if start restart1; then
  after=$(state)
  echo "PROBE $preset start after kill: ok, balance sum $([[ $after == "$before" ]] && echo unchanged || echo "CHANGED $after")"
  stop || echo "PROBE $preset stop after kill: exit nonzero"
else
  fail "start after kill"
fi
traverse after-kill || true
prune >"$work/rerun.log" 2>&1
echo "PROBE $preset prune-state again: exit $? $(grep -E 'Pruned state data|State pruning successful|Fatal|ERROR|rror' "$work/rerun.log" | cut -c1-200 | tr '\n' ' ')"
echo "PROBE $preset tmp after rerun: $(ls -A "$d/tmp" 2>/dev/null | tr '\n' ' ')"
traverse after-rerun || true
cp -a "$d" "$work/keep-done"
keep "$work/keep-done" keep-after-full-prune
( d=$work/keep-done; traverse keep-after-full-prune-state )
if start restart2; then
  after=$(state)
  echo "PROBE $preset start after rerun: ok, balance sum $([[ $after == "$before" ]] && echo unchanged || echo "CHANGED $after")"
  stop || echo "PROBE $preset stop after rerun: exit nonzero"
else
  fail "start after rerun"
fi

# The commands' own leftovers must not stop them.
mkdir -p "$d/tmp/keys-in-use"; echo x >"$d/tmp/genesis-brs-tmp-0"
"$bin" --datadir "$d" --db.preset "$preset" export genesis "$work/out.g" >"$work/export.log" 2>&1
echo "PROBE $preset export genesis over its own leftovers: exit $? size $(stat -c %s "$work/out.g" 2>/dev/null) $(grep -E 'Fatal|rror:' "$work/export.log" | head -2 | cut -c1-200)"
# Databases that an interrupted db transform left must stay.
mkdir -p "$d/tmp/leveldb-drc/gossip"; echo only-copy >"$d/tmp/leveldb-drc/gossip/CURRENT"
for cmd in "export genesis $work/out2.g" "snapshot prune-state --bloomfilter.size 256"; do
  mkdir -p "$d/tmp/leveldb-drc/gossip"; echo only-copy >"$d/tmp/leveldb-drc/gossip/CURRENT"
  "$bin" --datadir "$d" --db.preset "$preset" $cmd >"$work/left.log" 2>&1
  echo "PROBE $preset ${cmd%% --*} with transform leftovers: exit $? kept=$([[ -f $d/tmp/leveldb-drc/gossip/CURRENT ]] && echo yes || echo no) $(grep -oE 'interrupted db transform[^.]*' "$work/left.log" | head -1)"
done
