import subprocess,sys
P='ethapi/tx_trace.go'
M=[('partial result again','		if tooMany {\n','		if tooMany && false {\n'),
('limit one lower','if len(callTrace.Actions) == maxFilterResultCount {','if len(callTrace.Actions) == maxFilterResultCount-1 {'),
('limit one higher','if len(callTrace.Actions) == maxFilterResultCount {','if len(callTrace.Actions) == maxFilterResultCount+1 {'),
('no limit with count','if traceAdded == maxFilterResultCount {','if false {'),
('limit with count one lower','if traceAdded == maxFilterResultCount {','if traceAdded == maxFilterResultCount-1 {'),
('limit with count one higher','if traceAdded == maxFilterResultCount {','if traceAdded == maxFilterResultCount+1 {'),
('OLD CODE',None,None)]
bad=False
new=open(P).read(); old=subprocess.run(['git','show','2ac6c54cac79641319dd8c77ec78f82ab085a359:'+P],capture_output=True,text=True,check=True).stdout
for n,a,b in M:
    if a: assert new.count(a)==1,n
    open(P,'w').write(new.replace(a,b) if a else old)
    o=subprocess.run(['go','test','-vet=off','-count=1','-run','TestFilterResultCount','./ethapi'],capture_output=True,text=True).stdout
    f=[l.strip() for l in o.split('\n') if '--- FAIL' in l]; print('MUTANT',n,f); bad|=not f
open(P,'w').write(new); sys.exit(bad)
