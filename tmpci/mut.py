import subprocess,sys
P='gossip/evmstore/evmpruner/pruner.go';S='integration/status.go';D='integration/db.go';L='cmd/opera/launcher/snapshotcmd.go'
M=[('exact set kept',P,'name == ExactSetName || ',''),
('any name',P,'oldBloomFile.MatchString(name)','true'),
('temp file kept',P,r'(\.tmp)?$',r'$'),
('open end',P,r'(\.tmp)?$',r'(\.tmp)?'),
('lost+found counts',S,'		case lostAndFound:\n			continue\n',''),
('all names ignored',S,'		default:\n			return false\n','		default:\n			continue\n'),
('drop removes lost+found',D,'		if entry.Name() != lostAndFound {','		if true {'),
('drop does nothing',D,'			_ = os.RemoveAll(path.Join(chaindataDir, entry.Name()))\n',''),
('whole tmp removed',L,'_ = os.Remove(tmpDir) //','_ = os.RemoveAll(tmpDir) //'),
('own files kept',L,'''	defer func() {
		if err := evmpruner.RemoveUnfinished(tmpDir); err != nil {''','''	defer func() {
		if err := error(nil); err != nil {'''),
('empty tmp kept',L,'		_ = os.Remove(tmpDir) // works only if it\'s empty\n',''),
('write error ignored',P,'if err := inUse.writeError(); err != nil {','if err := inUse.writeError(); err != nil && false {'),
('genesis write error ignored',P,'extractGenesis(p.db, p.genesisRoot, inUse)','extractGenesis(p.db, p.genesisRoot, p.stateBloom)'),
('head keys deleted',P,'				} else if ok {\n					continue\n				}','				} else if ok && key[0] != 7 {\n					continue\n				}')]
bad=False
def run():
    p=subprocess.run(['go','test','-vet=off','-count=1','./gossip/evmstore/evmpruner','./integration'],capture_output=True,text=True)
    q=subprocess.run(['go','test','-vet=off','-count=1','-run','TestPruneState','./cmd/opera/launcher'],capture_output=True,text=True)
    return p.returncode or q.returncode,p.stdout+p.stderr+q.stdout+q.stderr
rc,o=run(); print('CLEAN',rc,o[-300:]); bad|=rc!=0
for n,f,a,b in M[int(sys.argv[1])::3]:
    raw=open(f,newline='').read(); s=raw.replace('\r\n','\n'); assert s.count(a)==1,n
    open(f,'w',newline='').write(s.replace(a,b)); rc,o=run(); open(f,'w',newline='').write(raw)
    print('MUTANT',n,rc,[l.strip() for l in o.split('\n') if '--- FAIL' in l or '.go:' in l and 'Error Trace' not in l and 'lvl' not in l][:3]); bad|='--- FAIL' not in o
sys.exit(bad)
