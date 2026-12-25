set -u
sed -i '/^func FakeNetEpochsRules/,/^}/s/4 \* time.Hour/5 * time.Second/' opera/rules.go
python3 - <<'P'
# a larger state that changes in every block
f='gossip/blockproc/evmmodule/evm.go'; s=open(f,newline='').read(); n='\r\n' if '\r\n' in s else '\n'
a='	newStateHash, err := p.statedb.Commit(true)'; assert s.count(a)==1
s=s.replace(a,'	for i := int64(1); i <= 3000; i++ {'+n+'p.statedb.SetBalance(common.BigToAddress(big.NewInt(1e9+i)), new(big.Int).SetUint64(uint64(p.block.Idx)*7+uint64(i)))'+n+'}'+n+'c := common.Address{0xcc}; p.statedb.SetCode(c, []byte{1, byte(p.block.Idx), byte(p.block.Idx>>8)})'+n+'for i := int64(1); i <= 500; i++ { p.statedb.SetState(c, common.BigToHash(big.NewInt(i)), common.BigToHash(new(big.Int).SetUint64(uint64(p.block.Idx)))) }'+n+a)
open(f,'w',newline='').write(s)
P
go build -o $W/opera ./cmd/opera || exit 1
python3 - <<'P'
f='gossip/evmstore/evmpruner/pruner.go'; s=open(f,newline='').read(); n='\r\n' if '\r\n' in s else '\n'
a='if batch.ValueSize() >= ethdb.IdealBatchSize {'; assert s.count(a)==1
s=s.replace(a,'if batch.ValueSize() >= 1 {'+n+'if k, _ := strconv.Atoi(os.Getenv("KILL")); k > 0 && count > k { fmt.Println("KILLED at", count); _ = syscall.Kill(os.Getpid(), syscall.SIGKILL); select {} }')
s=s.replace('import (','import ('+n+'"strconv"'+n+'"syscall"',1); open(f,'w',newline='').write(s)
P
go build -o $W/opera-kill ./cmd/opera || exit 1
cd $W; bad=0
O="--fakenet 1/1 --nat none --nodiscover --maxpeers 0 --port 0 --verbosity 3"
blk(){ curl -s -m 5 -H 'content-type: application/json' -d '{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}' localhost:18545 | grep -o '0x[0-9a-f]*' ; }
run(){ ./opera --datadir $1 $O --http --http.port 18545 ${4:-} > $1.log 2>&1 & p=$!
 a=""; for i in $(seq 1 30); do sleep 1; a=$(blk); [ -n "$a" ] && break; done; for i in $(seq 1 $2); do sleep 1; b=$(blk); [ $((b)) -gt $((a)) ] && break; done; kill -INT $p 2>/dev/null; wait $p; rc=$?
 [ -n "$b" ] && [ $((b)) -gt $((a)) ] && r=OK || { r=BAD; bad=1; }
 echo "RESULT $3: $r blocks $((a)) -> $((b)), exit $rc"
 [ $r = OK ] || grep -aE 'CRIT|Fatal|ERROR|panic|missing trie' $1.log | head -5 | cut -c1-400; }
prune(){ ./opera${3:-} --datadir $1 --fakenet 1/1 snapshot prune-state > $1.p.log 2>&1; rc=$?; echo "  prune $2: exit $rc $(grep -aoE 'KILLED at.*|Pruned state data.*|Fatal.*|Failed.*' $1.p.log | head -3 | cut -c1-200)"; grep -ac 'If this is interrupted, run prune-state again' $1.p.log | sed 's/^/  advice logged: /'; }
full(){ ./opera --datadir $1 --fakenet 1/1 snapshot traverse-rawstate > $1.t.log 2>&1; rc=$?; grep -aqE 'State is complete' $1.t.log && [ $rc = 0 ] && r=OK || { r=BAD; bad=1; tail -5 $1.t.log | cut -c1-300; }
 echo "STATE $2: $r $(grep -aoE 'State is complete.*' $1.t.log | cut -c1-120)"; }
for i in 1 2 3; do run base 60 "build state $i" "--gcmode archive"; done; full base "before"
cp -r base c1; prune c1 full; N=$(grep -a 'Pruned state data' c1.p.log | grep -oE 'nodes=[0-9,]*' | tr -dc 0-9); echo "N=$N"; full c1 "full prune"; run c1 60 "node started after a full prune"
for pc in 1 25 50 75 99; do k=$((N*pc/100)); [ $k -gt 0 ] || k=1
 rm -rf a b; cp -r base a; KILL=$k prune a "killed at $pc%" -kill; full a "after the kill at $pc%"; cp -r a b
 run b 60 "$pc%: node started directly"; full b "$pc%: after the node ran"
 prune a "again after $pc%"; full a "$pc%: after the second prune"; run a 60 "$pc%: node started after the second prune"
done
exit $bad
