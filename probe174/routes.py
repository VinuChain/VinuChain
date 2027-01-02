
import re, sys
src, dst, req, typ, name = sys.argv[1:]
out, inside, seen, keys = [], False, False, set()
def close():
    for key, val in (("Type", typ), ("Name", name)):
        if key not in keys:
            out.append('%s = "%s"\n' % (key, val))
for line in open(src):
    if inside and (line.startswith("[") or not line.strip()):
        close(); inside = False
    m = re.match(r'\[DBs\.Routing\.Table\.(.*)\]\s*$', line)
    if m and m.group(1).strip('"') == req:
        inside, seen, keys = True, True, set()
    elif inside:
        key = line.split("=")[0].strip()
        if key == "Type": line = 'Type = "%s"\n' % typ; keys.add(key)
        if key == "Name": line = 'Name = "%s"\n' % name; keys.add(key)
    out.append(line)
if inside: close()
if not seen: sys.exit("no section for " + req)
open(dst, "w").writelines(out)
