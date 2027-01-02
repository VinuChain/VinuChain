#!/usr/bin/env bash
# export_heal.sh <backend>. Needs PC_ROOT, OLD and NEW (binaries), and the
# source trees in ./old and ./new.
set -u
backend=$1
top=$PWD
preset=ldb-1
cases="gossip:drc evm-logs:drc evm-logs:fsh gossip-%d:drc gossip-%d:fsh"
if [[ $backend == pebble ]]; then preset=pbl-1; cases="$cases evm/M:drc"; fi
(cd old && PC_CASES="$cases" PC_PHASE=old-path go test -count=1 -v -timeout 15m -run '^TestPC$' ./integration 2>&1 | grep -E '^RESULT|^(FAIL|ok)' | cut -c1-300)
"$OLD" --datadir "$PC_ROOT/dump" --db.preset "$preset" dumpconfig > "$PC_ROOT/base.toml"
probe() { # source phase extra-env...
  local src=$1 phase=$2; shift 2
  (cd "$top/$src" && env "$@" PC_PHASE="$phase" go test -count=1 -v -run '^TestPC$' ./integration 2>&1) | grep -E '^RESULT|^FAIL|_test.go' | cut -c1-300
}
child() { # source step suffix extra-env...
  local src=$1 step=$2 suffix=$3; shift 3
  (cd "$top/$src" && env "$@" PC_STEP="$step" PC_CHILD_CASE="$case" PC_MODE=path PC_SUFFIX="$suffix" go test -count=1 -v -run '^TestPCChild$' ./integration 2>&1)
}
config() { # dir route-type name
  python3 "$PROBE/routes.py" "$PC_ROOT/base.toml" "$1/config.toml" "$req" "$2" "$3"
}
for pair in $cases; do
  req=${pair%:*}; suffix=${pair#*:}; type=$backend-$suffix
  case="$backend|$req|$suffix"
  id=$(printf '%s_%s_%s' "$backend" "$req" "$suffix" | sed 's#/#-#g; s/%//g')
  [[ -f "$PC_ROOT/$id.ok" ]] || continue
  store=store; [[ $req == *%d* ]] && store=epoch-%d
  orig="$PC_ROOT/$id"

  # export genesis: old and new binary, with the path route and with the same
  # stores moved back inside chaindata.
  if [[ $suffix == drc || $pair == evm-logs:fsh ]]; then
    for variant in old-path old2-path new-path old-local new-local; do
      root="$orig-x-$variant"; rm -rf "$root"; cp -a "$orig" "$root"
      name=$(python3 -c 'import os,sys;print(os.path.relpath(sys.argv[1],sys.argv[2]))' "$root/separate/$store" "$root/dd/chaindata/$type")
      if [[ $variant == *-local ]]; then
        mkdir -p "$root/dd/chaindata/$type"
        if [[ $store == store ]]; then name=moved-store; mv "$root/separate/store" "$root/dd/chaindata/$type/$name"
        else name=epoch-%d; mv "$root"/separate/epoch-* "$root/dd/chaindata/$type/"; fi
      fi
      config "$root" "$type" "$name" || continue
      bin=$OLD; [[ $variant == new-* ]] && bin=$NEW
      out=$(timeout 300 "$bin" --datadir "$root/dd" --config "$root/config.toml" export genesis "$root/out.g" 2>&1); status=$?
      echo "RESULT export $case $variant: exit=$status size=$(stat -c %s "$root/out.g" 2>/dev/null) sha=$(sha256sum "$root/out.g" 2>/dev/null | cut -c1-16) $([[ $status != 0 ]] && tail -3 <<<"$out" | tr '\n' ' ' | cut -c1-300)"
    done
  fi

  # db heal: crash in the middle of a flush, then heal with each binary.
  for at in 1 2 3 4 5 6; do
    crashed="$orig-k$at"; rm -rf "$crashed"; cp -a "$orig" "$crashed"
    child new crash "-k$at" PC_CRASH_AT=$at >/dev/null 2>&1; status=$?
    echo "RESULT crash $case at write $at: child exit nonzero=$([[ $status != 0 ]] && echo true || echo false) $(probe new dirty PC_CASE="$case" PC_SUFFIX="-k$at" | sed 's/^RESULT //')"
    for who in old new; do
      root="$orig-h$at$who"; rm -rf "$root"; cp -a "$crashed" "$root"
      out=$(child $who restart "-h$at$who"); status=$?
      echo "RESULT heal $case at $at $who: start before heal exit=$status $(grep -oE 'dirty state[^.]*' <<<"$out" | head -1 | cut -c1-120)"
      bin=$OLD; [[ $who == new ]] && bin=$NEW
      name=$(python3 -c 'import os,sys;print(os.path.relpath(sys.argv[1],sys.argv[2]))' "$root/separate/$store" "$root/dd/chaindata/$type")
      config "$root" "$type" "$name" || continue
      out=$(timeout 300 "$bin" --datadir "$root/dd" --config "$root/config.toml" db heal --experimental 2>&1); status=$?
      echo "RESULT heal $case at $at $who: heal exit=$status $([[ $status != 0 ]] && grep -iE 'fatal|crit|error' <<<"$out" | head -2 | tr '\n' ' ' | cut -c1-300) warned=$(grep -c 'routes on a path' <<<"$out")"
      out=$(child $who restart "-h$at$who"); status=$?
      echo "RESULT heal $case at $at $who: start after heal exit=$status $(grep -E 'Fatal:|CRIT' <<<"$out" | head -1 | cut -c1-300)"
    done
    probe new compare PC_CASE="$case" PC_A="-h${at}old" PC_B="-h${at}new" | sed "s#^RESULT compare#RESULT heal $case at $at old-vs-new#"
  done
done
