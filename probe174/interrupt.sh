#!/usr/bin/env bash
# usage: interrupt.sh <opera binary> <preset> <work dir> <fake key hex>
set -uo pipefail
bin=$1 preset=$2 work=$3 key=$4
d=$work/data
mkdir -p "$d"
flags=(--fakenet 1/1 --datadir "$d" --db.preset "$preset" --nodiscover --maxpeers 0 --port 0 --nat none)
node=
fail() { echo "PROBE FAIL: $*"; tail -40 "$work"/*.log; [[ -n $node ]] && kill -9 "$node"; exit 1; }
start() {
  "$bin" "${flags[@]}" --gcmode archive >"$work/$1.log" 2>&1 &
  node=$!
  for _ in $(seq 120); do
    [[ -S $d/opera.ipc ]] && "$bin" attach --datadir "$d" --exec 'eth.blockNumber' "$d/opera.ipc" >/dev/null 2>&1 && return 0
    kill -0 "$node" 2>/dev/null || { node=; return 1; }
    sleep 1
  done
  return 1
}
stop() { kill -INT "$node"; wait "$node"; local s=$?; node=; return $s; }
js() { "$bin" attach --exec "$1" "$d/opera.ipc" 2>&1; }
state() { js 'var s=0; for (var i=1;i<=3000;i+=7) { s+=Number(eth.getBalance("0x"+("0000000000000000000000000000000000000000"+i.toString(16)).slice(-40))) }; s'; }
traverse() { "$bin" --datadir "$d" --db.preset "$preset" snapshot traverse-state >"$work/$1.log" 2>&1; local s=$?; echo "PROBE $preset $1: traverse-state exit $s: $(grep -E 'State is complete|Fatal|ERROR|rror' "$work/$1.log" | head -3 | cut -c1-200 | tr '\n' ' ')"; return $s; }
prune() { "$bin" --datadir "$d" --db.preset "$preset" snapshot prune-state --bloomfilter.size 256; }

start build || fail "first start"
js "var a=personal.importRawKey('$key','pw'); personal.unlockAccount(a,'pw',0)" >/dev/null
for round in $(seq 0 14); do
  js "var a=eth.accounts[0]; for (var i=1;i<=200;i++) { var n=$round*200+i; eth.sendTransaction({from:a, to:'0x'+('0000000000000000000000000000000000000000'+n.toString(16)).slice(-40), value:n, gas:21000}) }" >/dev/null
  want=$(( (round+1)*200 ))
  for _ in $(seq 120); do
    [[ $(js 'eth.getTransactionCount(eth.accounts[0])') -ge $want ]] && break
    sleep 1
  done
done
before=$(state)
echo "PROBE $preset built: block $(js eth.blockNumber), balance sum $before, sent $(js 'eth.getTransactionCount(eth.accounts[0])')"
[[ $before =~ ^[0-9] && $before != 0 ]] || fail "no state"
stop || fail "stop after build"
traverse before || fail "head state before prune"

PRUNE_PROBE_BATCH=200 prune >"$work/killed.log" 2>&1 &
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
if start restart2; then
  after=$(state)
  echo "PROBE $preset start after rerun: ok, balance sum $([[ $after == "$before" ]] && echo unchanged || echo "CHANGED $after")"
  stop || echo "PROBE $preset stop after rerun: exit nonzero"
else
  fail "start after rerun"
fi
