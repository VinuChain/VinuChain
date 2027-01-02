import sys
p = sys.argv[1] + "/kvdb/flushable/synced_pool.go"
s = open(p).read()
mark = "\t// flush data\n"
assert s.count(mark) == 1
s = s.replace(mark, '''\tif f := os.Getenv("PROBE_FLUSH_STALL"); f != "" && len(p.wrappers) > 0 {
\t\tif os.Remove(f) == nil {
\t\t\tfmt.Println("PROBE stalled in flush")
\t\t\ttime.Sleep(120 * time.Second)
\t\t}
\t}
''' + mark)
for imp in ('"fmt"', '"os"', '"time"'):
    if imp not in s:
        s = s.replace("import (\n", "import (\n\t" + imp + "\n", 1)
open(p, "w").write(s)
