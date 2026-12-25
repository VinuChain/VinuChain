import subprocess,re,sys
K=int(sys.argv[1]); N=5
D='cmd/opera/launcher/'
X=D+'db-transform.go'; R=D+'db-replace.go'; H=D+'fixdirty.go'; C=D+'dbcmd.go'; I='integration/transform_status.go'; A='integration/assembly.go'
M=[
('no lock in db transform',X,'	unlock, err := integration.LockChaindata(chaindataDir)','	unlock, err := func() {}, error(nil)'),
('interrupted run not finished',X,'	if err := finishTransform(chaindataDir); err != nil {\n		return err\n	}\n	if err := checkOldTransformDir','	if err := checkOldTransformDir'),
('old folder ignored by db transform',X,'	if err := checkOldTransformDir(cfg.Node.DataDir); err != nil {\n		return err\n	}\n',''),
('links ignored',X,'	if err := checkLinks(chaindataDir, types); err != nil {','	if err := checkLinks(chaindataDir, types[:0]); err != nil {'),
('bad markers ignored',X,'	flushID, err := integration.ReadFlushID(chaindataDir, checkCache)\n	if err != nil {','	flushID, err := integration.ReadFlushID(chaindataDir, checkCache)\n	if false {'),
('used names not found',X,'found && !originals[db]','found && false'),
('space not checked',X,'	if err := checkSpace(chaindataDir, plan.Originals); err != nil {','	if err := error(nil); err != nil {'),
('moves not checked first',X,'	if err := checkMovable(chaindataDir, moved); err != nil {','	if err := checkMovable(chaindataDir, moved[:0]); err != nil {'),
('no marker for a new type',X,'		if err := writeFlushID(dbTypes, rename.Old, flushID); err != nil {','		_ = rename\n		if err := error(nil); err != nil {'),
('no marker in the copies',X,'db.Close(), writeFlushID(dbTypes, locator, flushID))','db.Close())'),
('table in two databases accepted',X,'				if other, ok := byReq[t.Req]; ok {','				if other, ok := byReq[t.Req]; ok && false {'),
('copies not compared',X,'	return verifyTables(oldDB, copies)','	_ = copies\n	return nil'),
('read error of the copying ignored',X,'		keys = keys[:0]\n		values = values[:0]\n	}\n	return it.Error()','		keys = keys[:0]\n		values = values[:0]\n	}\n	return nil'),
('metadata copied',X,'			if isMetadata(it.Key()) {','			if false {'),
('values not compared',X,'		if !bytes.Equal(got.Value(), want.Value()) {','		if false {'),
('other records ignored',X,'		if got == nil {\n			return fmt.Errorf(','		if got == nil {\n			continue\n		}\n		if got == nil {\n			return fmt.Errorf('),
('read error of the original ignored',X,'	if err := want.Error(); err != nil {','	if err := error(nil); err != nil {'),
('extra records accepted',X,'		if got.Next() {\n','		if got.Next() && false {\n'),
('read error of the copy ignored',X,'		if err := got.Error(); err != nil {','		if err := error(nil); err != nil {'),
('unrelated files removed',R,'		default:\n			return fmt.Errorf("%s isn','		case "mine":\n		default:\n			return fmt.Errorf("%s isn'),
('failed probe stays',R,'dir, chaindataDir, err), os.Remove(file))','dir, chaindataDir, err))'),
('database itself not probed',R,'[]string{filepath.Join(chaindataDir, string(db.Type)), dbPath(chaindataDir, db)}','[]string{filepath.Join(chaindataDir, string(db.Type))}'),
('old probe stays',R,'		_ = os.Remove(filepath.Join(dir, transformProbe)) // from an interrupted run\n',''),
('done move seen as failed',R,'		if left || !moved || leftErr != nil || movedErr != nil {','		if true || left || !moved || leftErr != nil || movedErr != nil {'),
('failed move seen as done',R,'		if left || !moved || leftErr != nil || movedErr != nil {','		if false && (left || !moved || leftErr != nil || movedErr != nil) {'),
('plan written before the copies are checked',X,'	tmpDbTypes := makeUncheckedCachedDBsProducers(copiesDir(chaindataDir))\n','	if err := writePlan(chaindataDir, plan); err != nil {\n		return err\n	}\n	tmpDbTypes := makeUncheckedCachedDBsProducers(copiesDir(chaindataDir))\n'),
('plan removed before the moves',R,'	err := replaceDBs(chaindataDir, planFile)\n','	text, _ := os.ReadFile(planFile)\n	_ = removeAll(planFile)\n	_ = os.WriteFile(planFile+"2", text, 0600)\n	err := replaceDBs(chaindataDir, planFile+"2")\n	_ = os.Remove(planFile + "2")\n'),
('finished moves done again',R,'		} else if moved {\n			continue // chaindata','		} else if moved && false {\n			continue // chaindata'),
('missing database not noticed',R,'		} else if !moved {\n','		} else if _ = moved; false {\n'),
('renames not done',R,'	for _, db := range plan.Renames {\n		if err := moveOnce','	for _, db := range plan.Renames[:0] {\n		if err := moveOnce'),
('node ignores an interrupted run',I,'	if _, err := os.Lstat(TransformPlan(chaindataDir)); os.IsNotExist(err) {','	if _, err := os.Lstat(TransformPlan(chaindataDir)); true || os.IsNotExist(err) {'),
('no lock at all',I,'	lock, _, err := fileutil.Flock(name)\n','	lock, _, err := fileutil.Flock(fmt.Sprint(name, os.Getpid(), len(os.Args)))\n	if err != nil {\n		lock, _, err = fileutil.Flock(name + ".2")\n	}\n'),
('no word about a leftover',A,'	warnTransformLeftover(chaindataDir)\n',''),
('start without the lock',A,'	unlock, err := LockChaindata(chaindataDir)\n','	unlock, err := func() {}, error(nil)\n'),
('checks not in the commands',C,'	if err := integration.CheckTransform(chaindataDir); err != nil {','	if err := error(nil); err != nil {'),
('check not in db heal',H,'	if err := integration.CheckTransform(path.Join(cfg.Node.DataDir, "chaindata")); err != nil {','	if _, err := path.Match("", ""); err != nil {'),
('export removes an old folder',D+'genesiscmd.go','	if err := checkOldTransformDir(cfg.Node.DataDir); err != nil {','	if err := error(nil); err != nil {'),
('prune-state removes an old folder',D+'snapshotcmd.go','	if err := checkOldTransformDir(cfg.Node.DataDir); err != nil {','	if err := error(nil); err != nil {'),
]
def run():
    p=subprocess.run(['go','test','-vet=off','-count=1','-v','-failfast','-timeout=900s','-run','Transform|CopyAndVerify|CopyComponent','./cmd/opera/launcher'],capture_output=True,text=True,errors='replace'); return p.returncode,p.stdout+p.stderr
def show(n,rc,o):
    print('MUTANT',n,'-> exit',rc)
    for l in o.split('\n'):
        if re.search(r'--- (FAIL|PASS|SKIP): ',l) and (not '--- PASS' in l or n=='CLEAN'): print('  CASE',l.strip())
        if 'lvl=' not in l and re.search(r'Error:|does not contain|^panic|\.go:\d+:\d+:|expected:|actual  :|^FAIL|^ok',l): print('  WHY',l.strip()[:220])
    sys.stdout.flush()
M=[m for m in M if m[0] in ('no marker for a new type','missing database not noticed')]; assert len(M)==2
for n,f,a,b in M:
    c=open(f,encoding='utf8').read().replace('\r\n','\n').count(a)
    if c!=1: sys.exit(f'{n}: found {c} times')
if len(sys.argv)>2: sys.exit()
bad=False
if K==0:
    rc,o=run(); show('CLEAN',rc,o)
    if rc: sys.exit('the tests fail without a mutant')
for i,(n,f,a,b) in enumerate(M):
    if i%N!=K: continue
    raw=open(f,newline='',encoding='utf8').read(); s=raw.replace('\r\n','\n')
    open(f,'w',newline='',encoding='utf8').write(s.replace(a,b)); rc,o=run(); open(f,'w',newline='',encoding='utf8').write(raw); show(n,rc,o)
    if rc==0 or '--- FAIL' not in o and 'timed out' not in o: bad=True; print('  NOT CAUGHT',n)
sys.exit(bad)
