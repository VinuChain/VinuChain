import subprocess,re,sys
K=int(sys.argv[1]); N=5
E='ethapi/tx_trace_replay.go'; T='ethapi/tx_trace.go'; G='gossip/block_replay.go'; P='payback/payback_rpc.go'; L='txtrace/trace_logger.go'
M=[
('status not compared',E,'	case status != receipt.Status:','	case false:'),
('gas not compared',E,'	case result.UsedGas != receipt.GasUsed:','	case false:'),
('refund not compared',E,'	case result.FeeRefund.Cmp(quota) != 0:','	case false:'),
('root not compared',E,'	if root != r.block.Root {','	if false {'),
('failed state read ignored',E,'		if stateErr := r.state.Error(); stateErr != nil {\n			err = stateErr\n		}\n',''),
('cancelled replay not noticed',E,'		if err := ctx.Err(); err != nil {\n			return nil, err\n		}\n		if tx.Skipped','		if tx.Skipped'),
('only the first conditions',E,'		if !errors.Is(err, errReplayMismatch) {','		if true {'),
('stake reads left out',E,'	r.readStakes(msg.From()','	_ = r.readStakes\n	(func(common.Address, *vm.EVM) {})(msg.From()'),
('skipped tx that runs is accepted',E,'		return fmt.Errorf("%w: the block skipped it", errReplayMismatch)','		return nil'),
('sfc tx traced',E,'tx.To() != nil && *tx.To() == sfc.ContractAddress','false && *tx.To() == sfc.ContractAddress'),
('quota left out',E,'	if quota == nil {','	if quota != nil {'),
('gas used not in the trace',E,'	tracer.SetGasUsed(result.UsedGas)\n',''),
('refund not in the trace',E,'	tracer.SetFeeRefund(result.FeeRefund)\n',''),
('unreadable trace replaced',T,'TxTraceByHash(ctx, tx.Hash()); err != nil {\n			return nil, err\n		}','TxTraceByHash(ctx, tx.Hash()); err != nil {\n			traces[i] = nil\n		}'),
('saved trace replaced',T,'			if !missing[i] {\n				continue\n			}\n',''),
('nothing saved',T,'} else if err := s.b.TxTraceSave(ctx, tx.Hash(), data); err != nil {','} else if _ = data; false {'),
('upgrade blocks replayed',G,'		if upgrade.Height == n+1 && ','		if false && '),
('all upgrade blocks refused',G,' && contractUpgrades(upgrade.Upgrades) != contractUpgrades(before)',' && upgrade.Upgrades != before'),
('current rules instead of the epoch',G,'store.GetHistoryEpochState(epoch)\n','store.GetHistoryEpochState(store.GetEpoch())\n'),
('shared EvmWriter',G,'	vmConfig.StatePrecompiles = map[common.Address]vm.PrecompiledStateContract{evmwriter.ContractAddress: writer}\n','	_, _ = vm.PrecompiledStateContract(writer), common.Address{}\n'),
('skipped txs left out',G,'	if len(block.SkippedTxs) != 0 {\n		// the same','	block = &inter.Block{Events: block.Events}\n	if len(block.SkippedTxs) != 0 {\n		// the same'),
('gas limit of the block',G,'		header.GasLimit = math.MaxUint64\n','		_ = math.MaxInt\n'),
('running tx not stopped',E,'	stop := context.AfterFunc(ctx, evm.Cancel)','	stop := func() bool { return true }'),
('no message for the time limit',E,'		if errors.Is(err, context.DeadlineExceeded) {','		if false {'),
('min gas price as base fee',G,'	minFee, computed := evmcore.BaseFeeFloorFor(rules), b.processingBaseFee(evmBlock, rules)','	minFee, computed := evmcore.BaseFeeFloorFor(rules), evmcore.BaseFeeFloorFor(rules)'),
('no old stake reads',G,'conditions(minFee, b.svc.paybackCache.OldBlockStakeReads)','conditions(minFee, b.svc.paybackCache.BlockStakeReads)'),
('no second try before Elemont',G,'		res = append(res, conditions(computed, b.svc.paybackCache.BlockStakeReads))\n	}\n	return res','		_ = computed\n	}\n	return res'),
('min fee in the second try before Elemont',G,'conditions(computed, b.svc.paybackCache.BlockStakeReads))\n	}\n	return res','conditions(minFee, b.svc.paybackCache.BlockStakeReads))\n	}\n	return res'),
('no min fee after Elemont',G,'			res = append(res, conditions(minFee, b.svc.paybackCache.BlockStakeReads))','			_ = minFee'),
('always two tries before Elemont',G,'	if (otherFee || rules.Upgrades.Podgorica) &&\n		b.closeToUpgrade(n, func(before, after opera.Upgrades) bool { return !before.Elemont && after.Elemont }) {','	if otherFee || rules.Upgrades.Podgorica {'),
('two tries near any upgrade before Elemont',G,'return !before.Elemont && after.Elemont }','return true }'),
('always two tries after Elemont',G,'		if otherFee && b.closeToUpgrade(n, func(_, _ opera.Upgrades) bool { return true }) {','		if otherFee {'),
('blocks after an upgrade',G,'		if n < h+upgradeDistance && ','		if '),
('blocks before an upgrade',G,' && h < n+upgradeDistance && ',' && '),
('genesis rules as an upgrade',G,'	for i := 1; i < len(heights); i++ {','	for i := range heights {\n		if i == 0 {\n			return true\n		}'),
('old reads: more gas',P,'const oldStakeReadGas = 21_000','const oldStakeReadGas = 5_000_000'),
('old reads: another caller',P,'vm.AccountRef(sender), contract, data, oldStakeReadGas','vm.AccountRef(contract), contract, data, oldStakeReadGas'),
('old reads: totals without a stake',P,'		if stake.Cmp(minStake) < 0 {\n			return\n		}\n		if _, err := read(sfc','		_, _ = stake, minStake\n		if _, err := read(sfc'),
('trace without the root error',L,'		tr.rootTrace.AddTrace(GetErrorTraceFromLogger(tr))\n',''),
]
M=[m for m in M if m[0]=='nothing saved']; assert len(M)==1
def run():
    p=subprocess.run(['go','test','-vet=off','-count=1','-v','-timeout=180s','-run','Trace|Replay|CloseToUpgrade|StakeReads','./ethapi','./gossip','./payback','./txtrace'],capture_output=True,text=True); return p.returncode,p.stdout+p.stderr
def show(n,rc,o):
    print('MUTANT',n,'-> exit',rc)
    for l in o.split('\n'):
        if re.search(r'--- (FAIL|PASS|SKIP): ',l) and (not '--- PASS' in l or n=='CLEAN'): print('  CASE',l.strip())
        if 'lvl=' not in l and re.search(r'Error:|does not contain|panic|\.go:\d+:\d+:|expected:|actual  :|^FAIL|^ok',l): print('  WHY',l.strip()[:220])
    sys.stdout.flush()
if K==0:
    for n,f,a,b in M: assert open(f).read().replace('\r\n','\n').count(a)==1,n
bad=False
rc,o=run(); show('CLEAN',rc,o); bad|=rc!=0
if bad: sys.exit('the tests fail without a mutant')
for i,(n,f,a,b) in enumerate(M):
    if i%N!=K: continue
    raw=open(f,newline='').read(); s=raw.replace('\r\n','\n'); assert s.count(a)==1,n
    open(f,'w',newline='').write(s.replace(a,b)); rc,o=run(); open(f,'w',newline='').write(raw); show(n,rc,o); bad|=rc==0 or '--- FAIL' not in o and 'timed out' not in o
sys.exit(bad)
