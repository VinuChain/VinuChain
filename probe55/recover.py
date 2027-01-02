"""Makes data folders on which v2.0.51 keeps failing to start, and tests ways out on copies.

recover.py <v2.0.51 opera> <no-search opera> <ldbtool> <work dir> <keys> <table KiB> <mode>
mode: stuck (make stuck folders, try every way out) or size (only time `db compact`)
"""
import glob, json, os, re, shutil, signal, socket, subprocess, sys, threading, time
import rlp
from eth_keys import keys
from eth_utils import keccak

V51, NOSEARCH, TOOL, WORK, KEYS, TABLE, MODE = sys.argv[1:8]
KEY = keys.PrivateKey(bytes.fromhex('7f947dbc55f9c12cf976ed5adaa62d1935a6659d659035efad789a98b19f94ee'))
MSG = 'failed to recover pruning'
LIMIT = 5          # systemd gives up after five starts
T0 = time.time()


def say(*a):
    print('%5ds' % (time.time() - T0), *a, flush=True)


def main_db(d):
    return f'{d}/chaindata/leveldb-fsh/main'


def files(d):
    return len(glob.glob(f'{main_db(d)}/*.ldb'))


def size(d):
    n = 0
    for root, _, fs in os.walk(d):
        for f in fs:
            try:
                n += os.lstat(f'{root}/{f}').st_size
            except FileNotFoundError:
                pass
    return n


class Ipc:
    def __init__(self, path):
        self.s = socket.socket(socket.AF_UNIX)
        self.s.settimeout(60)
        self.s.connect(path)
        self.f = self.s.makefile('rb')

    def call(self, method, *params):
        self.s.sendall(json.dumps({'jsonrpc': '2.0', 'id': 1, 'method': method, 'params': params}).encode())
        r = json.loads(self.f.readline())
        if 'error' in r:
            raise RuntimeError(f"{method}: {r['error'].get('message')}")
        return r['result']


class Node:
    """One start. ok is False if the start stopped in the prune search."""

    def __init__(self, d, binary=V51, flags=('--fakenet=0/1',), port=40001):
        ldb = main_db(d)
        for f in ('LOG', 'LOG.old'):   # LevelDB's own text log, not data
            if os.path.exists(f'{ldb}/{f}'):
                os.remove(f'{ldb}/{f}')
        self.d, self.t = d, time.time()
        sock = f'/tmp/o{port}.ipc'
        if os.path.exists(sock):
            os.remove(sock)
        with open(f'{d}.log', 'w') as log:
            self.p = subprocess.Popen([binary, '--datadir', d, '--port', str(port), '--nat=none', '--nodiscover', '--bootnodes=',
                                       '--ipcpath', sock, '--verbosity=3', *flags], stdout=log, stderr=log)
        self.ok = None
        while time.time() - self.t < 180:
            if self.p.poll() is not None:
                break
            try:
                self.ipc = Ipc(sock)
                self.ipc.call('eth_blockNumber')
                self.ok = True
                return
            except (OSError, ValueError):
                time.sleep(0.05)
        text = open(f'{d}.log').read()
        if self.ok is None and self.p.poll() is not None and MSG in text and 'no such file or directory' in text:
            self.ok = False
            self.fatal = [x for x in text.splitlines() if x.startswith('Fatal:')][-1]
            return
        print(text[-3000:])
        raise SystemExit('unexpected result of a start')

    def stop(self):
        self.p.send_signal(signal.SIGINT)
        if self.p.wait(120) != 0:
            say('note: exit code', self.p.returncode)

    def work(self):
        """What LevelDB did in this start."""
        ldb = main_db(self.d)
        text = ''.join(open(f'{ldb}/{f}', errors='replace').read() for f in ('LOG.old', 'LOG') if os.path.exists(f'{ldb}/{f}'))
        begun = re.findall(r'table@compaction (L\d\S+ -> L\S+ S\S+)', text)
        done = len(re.findall(r'table@compaction committed', text)) + len(re.findall(r'table@move', text))
        stat = re.findall(r'version@stat F·(\[.*?\]).*?Sc·(\[.*?\])', text)
        return {'begun': begun, 'done': done, 'removed': len(re.findall(r'table@remove removed', text)),
                'levels_first': stat[0] if stat else None, 'levels_last': stat[-1] if stat else None}


def chain(ipc, number=None):
    head = ipc.call('eth_getBlockByNumber', number or 'latest', False)
    zero = ipc.call('eth_getBlockByNumber', '0x0', False)
    return {'genesis': zero['hash'], 'head': head['number'], 'hash': head['hash'], 'stateRoot': head['stateRoot'],
            'receiver': ipc.call('eth_getBalance', '0x' + '77' * 20, head['number']), 'chainId': ipc.call('eth_chainId')}


def genesis_id(d):
    return re.findall(r'Genesis is already written.*genesis=(\w+)', open(f'{d}.log').read())[-1]


def tx(ipc, nonce, cid):
    n = lambda x: x.to_bytes((x.bit_length() + 7) // 8, 'big')
    f = [n(nonce), n(int(ipc.call('eth_gasPrice'), 16) * 3), n(21000), b'\x77' * 20, n(10 ** 15 + nonce), b'']
    s = KEY.sign_msg_hash(keccak(rlp.encode(f + [n(cid), b'', b''])))
    ipc.call('eth_sendRawTransaction', '0x' + rlp.encode(f + [n(s.v + cid * 2 + 35), n(s.r), n(s.s)]).hex())


def make_base(d):
    n = Node(d, flags=('--fakenet=1/1',))
    peer = Node(f'{d}-peer', port=40002)   # a validator without a peer sends no events
    enode = re.sub(r'@.*', '@127.0.0.1:40002', peer.ipc.call('admin_nodeInfo')['enode'])
    n.ipc.call('admin_addPeer', enode)
    cid = int(n.ipc.call('eth_chainId'), 16)
    for i in range(30):
        tx(n.ipc, i, cid)
        end = time.time() + 240
        while int(n.ipc.call('eth_getBalance', '0x' + '77' * 20, 'latest'), 16) != sum(10 ** 15 + j for j in range(i + 1)):
            if time.time() > end:
                print(open(f'{d}.log').read()[-3000:])
                raise SystemExit(f'transaction {i} is not in a block')
            time.sleep(0.2)
    say('the chain has', int(n.ipc.call('eth_blockNumber'), 16), 'blocks')
    n.stop()
    peer.stop()
    shutil.rmtree(f'{d}-peer')
    subprocess.run([TOOL, 'bigfill' if MODE in ('full', 'killstart') else 'fill', main_db(d), KEYS, TABLE], check=True)
    say('filled', files(d), 'files,', size(d) >> 20, 'MiB')
    n = starts(d, 300 if MODE == 'full' else 1, 'first start of the base folder')[0]
    if not n:
        raise SystemExit('the base folder itself does not start')
    c = chain(n.ipc)
    n.stop()
    c['genesisID'] = genesis_id(d)
    say('base folder:', files(d), 'table files,', size(d) >> 20, 'MiB,', c)
    assert int(c['head'], 16) >= 5 and int(c['receiver'], 16) == sum(10 ** 15 + i for i in range(30))
    return c


def good(d, n, want, rnd):
    got = chain(n.ipc)
    got['genesisID'] = genesis_id(d)
    n.stop()
    r = subprocess.run([TOOL, 'check', main_db(d), KEYS, str(rnd)], capture_output=True, text=True)
    same = got == want and r.returncode == 0
    say('   same genesis ID, head, state root and balance:', got == want, '|', r.stdout.strip() or r.stderr[-300:])
    if not same:
        print(got, want)
        raise SystemExit('DATA DIFFERS')


def starts(d, limit, label, pause=0.0, cold=False, binary=V51):
    """Starts until one works. Returns (node or None, failures)."""
    for i in range(limit):
        if cold:
            subprocess.run('sync; echo 3 | sudo tee /proc/sys/vm/drop_caches >/dev/null', shell=True, check=True)
        n = Node(d, binary)
        if n.ok:
            say(f'   {label}: start {i + 1} worked')
            return n, i
        w = n.work()
        if i < 6 or i % 10 == 9:
            say(f"   {label}: start {i + 1} failed after {time.time() - n.t:.1f}s, compactions begun {w['begun'][:3]}{'...' if len(w['begun']) > 3 else ''}",
                f"finished {w['done']}, files removed {w['removed']}, levels {w['levels_first']} -> {w['levels_last']}")
        time.sleep(pause)
    say(f'   {label}: none of {limit} starts worked')
    return None, limit


def more(d, want, rnd, label):
    for i in (1, 2):
        n, f = starts(d, LIMIT, f'{label}, extra restart {i}')
        if not n:
            return False
        good(d, n, want, rnd)
    return True


def compact(d, timed):
    peak, stop = [size(d)], threading.Event()
    before = peak[0]
    old = set(os.listdir(main_db(d)))
    for f in ('LOG', 'LOG.old'):
        if os.path.exists(f'{main_db(d)}/{f}'):
            os.remove(f'{main_db(d)}/{f}')

    def watch():
        while not stop.wait(10 if MODE == 'full' else 0.5):
            peak[0] = max(peak[0], size(d))
    w = threading.Thread(target=watch)
    w.start()
    t = time.time()
    r = subprocess.run(['/usr/bin/time', '-f', 'MAXRSS %M KiB', V51, '--datadir', d, '--fakenet=0/1', 'db', 'compact'], capture_output=True, text=True)
    t = time.time() - t
    say('   memory peak of db compact:', re.findall(r'MAXRSS .*', r.stderr))
    out = r.stdout + r.stderr
    print('LevelDB table after compacting:', out[out.rfind('Stats after compaction'):][:1500])
    stop.set()
    w.join()
    say(f'   db compact: exit {r.returncode}, {t:.0f}s, before {before >> 20} MiB, peak {peak[0] >> 20} MiB, after {size(d) >> 20} MiB, {files(d)} files,',
        f'{(before >> 20) / t:.0f} MiB/s')
    new = [f for f in os.listdir(main_db(d)) if f.endswith('.ldb') and f not in old]
    say(f'   files left from before {files(d) - len(new)}, new {len(new)} with {sum(os.path.getsize(main_db(d) + "/" + f) for f in new) >> 20} MiB')
    log = ''.join(open(f'{main_db(d)}/{f}', errors='replace').read() for f in ('LOG.old', 'LOG') if os.path.exists(f'{main_db(d)}/{f}'))
    lines = [x for x in log.splitlines() if 'table@compaction' in x or 'table@move' in x]
    say(f"   {len(lines)} log lines; {len([x for x in lines if 'committed' in x])} compactions, {len([x for x in lines if 'table@move' in x])} moves")
    print('\n'.join(lines[:6] + lines[-6:]))
    if r.returncode:
        print((r.stdout + r.stderr)[-3000:])
    return r.returncode == 0


def copy(a, b):
    shutil.rmtree(b, ignore_errors=True)
    subprocess.run(['cp', '-a', a, b], check=True)
    return b


os.makedirs(WORK, exist_ok=True)
live = f'{WORK}/live'
want = make_base(live)
if MODE == 'kill':   # `db compact` is killed part way, then the node starts, then it is finished
    for rnd in range(1, 6):
        subprocess.run([TOOL, 'load', main_db(live), KEYS, str(rnd)], check=True)
    for after in (1, 4, 10, 18):
        d = copy(live, f'{WORK}/try')
        for sig in (signal.SIGKILL, signal.SIGINT):
            p = subprocess.Popen([V51, '--datadir', d, '--fakenet=0/1', 'db', 'compact'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            time.sleep(after)
            running = p.poll() is None
            p.send_signal(sig)
            say(f'stopped with {sig.name} after {after}s, was running: {running}, exit {p.wait()}')
        n, f = starts(d, 50, 'after the stopped compaction')
        good(d, n, want, 5)
        compact(d, False)
        n, _ = starts(d, LIMIT, 'after a full one')
        good(d, n, want, 5)
    sys.exit()
if MODE == 'full':   # mainnet size; the work folder is on btrfs, so copies are free
    cold = TABLE == 'cold'
    seed = int(os.environ['SEED']) * 100

    def clone(a, b):
        shutil.rmtree(b, ignore_errors=True)
        subprocess.run(['cp', '-a', '--reflink=always', a, b], check=True)
        return b

    def one(d, limit, label, hold=0, binary=V51):
        n, f = starts(d, limit, label, cold=cold, binary=binary)
        if n:
            a = n.work()
            time.sleep(hold)
            b = n.work()
            say(f"   {label}: {f} failed first. At the end of the start: {a['done']} compactions or moves, removed {a['removed']}, levels {a['levels_last']}",
                f"| {hold}s later: {b['done']}, removed {b['removed']}, levels {b['levels_last']}" if hold else '')
            got = chain(n.ipc)
            n.stop()
            got['genesisID'] = genesis_id(d)
            assert got == want, got
        return f

    def rounds(d, count, label, rnd):
        out = []
        for _ in range(count):
            rnd += 1
            subprocess.run([TOOL, 'bigload', main_db(d), KEYS, str(rnd + seed)], check=True)
            out.append(one(d, 60, f'{label}, round {rnd}'))
        say(f'RESULT {label}: failed starts in each round: {out}')
        return rnd

    rnd = rounds(live, 12, 'before compacting', 0)
    subprocess.run([TOOL, 'bigload', main_db(live), KEYS, str(rnd + 1 + seed)], check=True)
    rnd += 1
    other = clone(live, f'{WORK}/other')
    say('RESULT not compacted, starts that failed:', one(other, 60, 'the copy that is not compacted'))
    shutil.rmtree(other)
    before = clone(live, f'{WORK}/before')
    same = lambda src, k, label, **a: [one(clone(src, f'{WORK}/try'), 60, f'{label}, copy {i}', **a) for i in range(k)]
    say('RESULT same snapshot, v2.0.51, failed starts on 15 fresh copies:', same(before, 15, 'snapshot, v2.0.51'))
    say('RESULT same snapshot, no-search build, failed starts on 15 fresh copies:', same(before, 15, 'snapshot, no search', binary=NOSEARCH))
    ns = clone(before, f'{WORK}/ns')
    say('RESULT no-search build, one folder restarted 10 times:', [one(ns, 60, f'no search, restart {i}', binary=NOSEARCH) for i in range(10)])
    shutil.rmtree(ns)
    if not compact(live, True):
        raise SystemExit('compact failed')
    done = clone(live, f'{WORK}/done')
    say('RESULT straight after compacting, v2.0.51, failed starts on 15 fresh copies:', same(done, 15, 'after compacting'))
    say('RESULT straight after compacting, no-search build, failed starts on 5 fresh copies:', same(done, 5, 'after compacting, no search', binary=NOSEARCH))
    say('RESULT after compacting, one folder restarted 10 times:', [one(live, 60, f'after compacting, restart {i}', 60 if i == 0 else 0) for i in range(10)])
    rnd = rounds(live, 12, 'after compacting', rnd)
    shutil.rmtree(f'{WORK}/try')
    r = subprocess.run([TOOL, 'bigcheck', main_db(live), KEYS, str(rnd)], capture_output=True, text=True)
    say('RESULT data check:', r.stdout.strip() or r.stderr[-500:])
    sys.exit(r.returncode)


if MODE == 'killstart':   # stop signals at random moments of a start; TABLE: stuck or good
    import random
    random.seed(int(os.environ['SEED']))
    rnd = 1
    subprocess.run([TOOL, 'bigload', main_db(live), KEYS, '1'], check=True)
    if TABLE == 'good':
        assert compact(live, False)
    res, last = {}, {}
    for i in range(300):
        text_was = ''
        with open(f'{live}.log', 'w') as log:
            p = subprocess.Popen([V51, '--datadir', live, '--fakenet=1/1' if i % 2 else '--fakenet=0/1', '--port', '40001', '--nat=none', '--nodiscover', '--bootnodes=',
                                  '--ipcpath', '/tmp/ks.ipc', '--verbosity=3'], stdout=log, stderr=log)
            t = random.uniform(0, 0.5 if TABLE == 'stuck' else 1.6)
            time.sleep(t)
            sig = signal.SIGTERM if i % 3 == 0 else signal.SIGINT
            p.send_signal(sig)
            code = p.wait(120)
        text = open(f'{live}.log').read()
        fatal = [x for x in text.splitlines() if x.startswith(('Fatal', 'panic'))]
        kind = 'killed at once' if code < 0 else 'clean stop' if 'Got interrupt' in text else 'had already failed: ' + (fatal[0][:70] if fatal else f'exit {code}')
        last_line = [x for x in text.splitlines() if x.startswith(('INFO', 'WARN', 'ERROR'))]
        if code < 0:
            k = last_line[-1][28:58].strip() if last_line else 'nothing logged yet'
            last[k] = last.get(k, 0) + 1
        res[kind] = res.get(kind, 0) + 1
        if 'dirty' in text or 'heal' in text:
            raise SystemExit('DIRTY after a kill\n' + text[-1500:])
    say('RESULT 300 signals:', res)
    say('last log line before the kill:', dict(sorted(last.items(), key=lambda x: -x[1])))
    if TABLE == 'stuck':
        assert compact(live, False)
    n, f = starts(live, LIMIT, 'afterwards')
    got = chain(n.ipc)
    got['genesisID'] = genesis_id(live)
    n.stop()
    if TABLE == 'stuck':   # in the good job a validator may have added blocks
        assert got == want, got
    r = subprocess.run([TOOL, 'bigcheck', main_db(live), KEYS, '1'], capture_output=True, text=True)
    say('RESULT failed starts afterwards:', f, '| same chain:', got == want, got['head'], '|', r.stdout.strip() or r.stderr[-400:])
    sys.exit(r.returncode)


def cmd(label, *args, binary=V51, pre=()):
    t = time.time()
    r = subprocess.run([*pre, binary, *args], capture_output=True, text=True)
    lines = [x for x in (r.stdout + r.stderr).splitlines() if re.search(r'Fatal|rror|ERROR|WARN|dirty|denied|panic', x)]
    say(f'{label}: exit {r.returncode} after {time.time() - t:.1f}s', lines[-4:])
    return r.returncode


if MODE == 'misc':
    for rnd in range(1, 4):
        subprocess.run([TOOL, 'load', main_db(live), KEYS, str(rnd)], check=True)
    for preset in ('ldb-1', 'legacy-ldb', 'pbl-1', 'legacy-pbl'):
        d = copy(live, f'{WORK}/try')
        cmd(f'PRESET {preset}', '--datadir', d, '--fakenet=0/1', f'--db.preset={preset}', 'db', 'compact')
        say('   chaindata now:', sorted(os.listdir(f'{d}/chaindata')), files(d), 'files in main')
        n, _ = starts(d, LIMIT, 'start with the default preset')
        good(d, n, want, 3)
    for label, d in (('does not exist', f'{WORK}/nothing'), ('is the chaindata folder itself', f'{live}/chaindata')):
        cmd(f'WRONG DATADIR, {label}', '--datadir', d, '--fakenet=0/1', 'db', 'compact')
        say('   it now holds:', [os.path.relpath(os.path.join(a, x), d) for a, b, c in os.walk(d) for x in b][:20] if os.path.exists(d) else 'still missing')
        shutil.rmtree(f'{live}/chaindata/chaindata', ignore_errors=True)
    for label, where in (('after', ()),):
        d = copy(live, f'{WORK}/try')
        cmd('ORDER db compact --datadir', 'db', 'compact', '--datadir', d)
        say('  ', files(d), 'files in main')
    d = copy(live, f'{WORK}/try')
    n, _ = starts(d, LIMIT, 'node for the running test')
    cmd('NODE RUNNING', '--datadir', d, '--fakenet=0/1', 'db', 'compact')
    say('   node still answers, block', n.ipc.call('eth_blockNumber'))
    good(d, n, want, 3)
    d = copy(live, f'{WORK}/try')
    cmd('AS ROOT', '--datadir', d, '--fakenet=0/1', 'db', 'compact', pre=('sudo',))
    say('   files of root:', subprocess.run(f'find {d} -user root | wc -l', shell=True, capture_output=True, text=True).stdout.strip())
    cmd('   the next start as the normal user', '--datadir', d, '--fakenet=0/1', 'db', 'compact')
    subprocess.run(['sudo', 'chown', '-R', str(os.getuid()), d], check=True)
    n, _ = starts(d, LIMIT, 'after chown')
    good(d, n, want, 3)
    sys.exit()

if MODE == 'dirty':
    d = copy(live, f'{WORK}/try')
    subprocess.run([TOOL, 'dirty', main_db(d)], check=True)
    cmd('DIRTY, db compact', '--datadir', d, '--fakenet=0/1', 'db', 'compact')
    cmd('DIRTY, normal start', '--datadir', d, '--fakenet=0/1', '--nodiscover', '--bootnodes=', '--port=40001')
    cmd('DIRTY, db heal', '--datadir', d, '--fakenet=0/1', 'db', 'heal', '--experimental')
    cmd('DIRTY, db compact after heal', '--datadir', d, '--fakenet=0/1', 'db', 'compact')
    # real crashes: a validator that makes blocks is killed at a random moment
    import random
    d = copy(live, f'{WORK}/try')
    peer = Node(copy(live, f'{WORK}/peer'), port=40002)
    enode = re.sub(r'@.*', '@127.0.0.1:40002', peer.ipc.call('admin_nodeInfo')['enode'])
    nonce, heads, res, end = 30, [], {}, time.time() + 900
    for i in range(60):
        if time.time() > end:
            break
        n = Node(d, flags=('--fakenet=1/1',))
        if not n.ok:
            res['stuck start'] = res.get('stuck start', 0) + 1
            continue
        n.ipc.call('admin_addPeer', enode)
        t, stop = 0, random.uniform(1, 9)
        cid = int(n.ipc.call('eth_chainId'), 16)
        while t < stop:
            try:
                tx(n.ipc, int(n.ipc.call('eth_getTransactionCount', '0x' + KEY.public_key.to_canonical_address().hex(), 'pending'), 16), cid)
            except RuntimeError:
                pass
            time.sleep(0.1)
            t += 0.1
        heads.append(int(n.ipc.call('eth_blockNumber'), 16))
        n.p.send_signal(signal.SIGKILL)
        n.p.wait()
        c = cmd(f'KILLED at block {heads[-1]}, db compact', '--datadir', d, '--fakenet=1/1', 'db', 'compact')
        res[f'compact exit {c}'] = res.get(f'compact exit {c}', 0) + 1
        if c:
            break
    say('RESULT kills', res, 'heads', heads)
    peer.stop()
    sys.exit()

if MODE == 'disk':
    for rnd in range(1, 6):
        subprocess.run([TOOL, 'load', main_db(live), KEYS, str(rnd)], check=True)
    mib = size(live) >> 20
    for free in (20, 80, 150):
        img, mnt = f'{WORK}/img', f'{WORK}/mnt'
        sh = lambda c: subprocess.run(c, shell=True, check=True)
        sh(f'rm -f {img}; truncate -s {mib * 2 + 30000}M {img}; mkfs.ext4 -q -m 0 {img}; mkdir -p {mnt}; sudo mount -o loop {img} {mnt}; sudo chown $USER {mnt}')
        d = copy(live, f'{mnt}/d')
        s = os.statvfs(mnt)
        sh(f'fallocate -l {(s.f_bavail * s.f_frsize >> 20) - free}M {mnt}/filler')
        cmd(f'DISK with {free} MiB free', '--datadir', d, '--fakenet=0/1', 'db', 'compact')
        s = os.statvfs(mnt)
        say('   free now:', s.f_bavail * s.f_frsize >> 20, 'MiB,', files(d), 'files')
        cmd('   again, still full', '--datadir', d, '--fakenet=0/1', 'db', 'compact')
        os.remove(f'{mnt}/filler')
        compact(d, False)
        n, _ = starts(d, LIMIT, 'after making room and compacting again')
        good(d, n, want, 5)
        sh(f'sudo umount {mnt}')
    sys.exit()

if MODE == 'last':   # how long does the cure last?
    rnd = 0
    for run, (pause, cure) in enumerate(((0, False), (0, True), (12, False), (12, True))):
        if cure:
            compact(live, False)
        row, end = [], time.time() + 420
        while len(row) < 50 and time.time() < end:
            rnd += 1
            subprocess.run([TOOL, 'load', main_db(live), KEYS, str(rnd)], check=True)
            n, f = starts(live, 200, 'x') if False else (None, 0)
            while True:
                n = Node(live)
                if n.ok or f > 200:
                    break
                f += 1
            row.append(f)
            time.sleep(pause)
            n.stop()
        say(f"RESULT {'after db compact' if cure else 'without db compact'}, node runs {pause}s before each stop: {len(row)} rounds of writing and restarting,",
            f'{sum(x > 0 for x in row)} got stuck at least once, failures {row}, first failure in round {next((i + 1 for i, x in enumerate(row) if x), None)}, files {files(live)}')
    n = Node(live)
    while not n.ok:
        n = Node(live)
    good(live, n, want, rnd)
    sys.exit()

if MODE == 'size':
    for rnd in range(1, 6):
        subprocess.run([TOOL, 'load', main_db(live), KEYS, str(rnd)], check=True)
    say('   other children before:', __import__('resource').getrusage(__import__('resource').RUSAGE_CHILDREN).ru_maxrss >> 10, 'MiB')
    subprocess.run(['/usr/bin/time', '-v', V51, '--datadir', copy(live, f'{WORK}/t'), '--fakenet=0/1', 'db', 'compact'], stdout=subprocess.DEVNULL, stderr=open('/tmp/tv', 'w'))
    say('   /usr/bin/time:', [x.strip() for x in open('/tmp/tv') if 'Maximum resident' in x or 'Elapsed' in x])
    compact(live, True)
    n, _ = starts(live, LIMIT, 'after db compact')
    good(live, n, want, 5)
    sys.exit()

stuck, rnd, first, count, hist = [], 0, 0, 0, []
ROUNDS, TIME, WANT = 400, int(os.environ.get('SEARCH_SECONDS', '1200')), 3
t_end = time.time() + TIME
while time.time() < t_end and len(stuck) < WANT and count < ROUNDS:
    rnd, count = rnd + 1, count + 1
    subprocess.run([TOOL, 'load', main_db(live), KEYS, str(rnd)], check=True)
    pre = copy(live, f'{WORK}/pre') if os.environ.get('KEEP_PRE') else None
    fails = []
    for i in range(LIMIT):
        n = Node(live)
        if n.ok:
            n.stop()
            break
        fails.append(n.work())
        if i == 0:
            say(f'round {rnd}: {n.fatal}')
    if not fails:
        continue
    first += 1
    hist.append(len(fails))
    for i, w in enumerate(fails):
        say(f"   start {i + 1} failed: compactions begun {w['begun'][:3]}, finished {w['done']}, files removed {w['removed']}, levels {w['levels_first']} -> {w['levels_last']}")
    if len(fails) == LIMIT:
        s = copy(live, f'{WORK}/stuck{len(stuck) + 1}')
        stuck.append((s, rnd))
        say(f'STUCK folder {len(stuck)}: {LIMIT} starts in a row failed, {files(s)} table files')
        n, f = starts(live, 200, 'leaving the stuck state')
        if not n:
            break
        n.stop()
    else:
        say(f'round {rnd}: start {len(fails) + 1} worked')
say(f'SUMMARY search: {count} restarts, {first} failed, failures in a row (max {LIMIT} counted) {hist}, stuck folders {len(stuck)}')

for k, (s, rnd) in enumerate(stuck, 1):
    say(f'=== stuck folder {k}')
    d = f'{WORK}/try'
    res = {}
    for label, pause, cold in (('a: v2.0.51 again', 3, False), ('a2: v2.0.51 again, cold disk cache', 0, True)):
        copy(s, d)
        t = time.time()
        n, f = starts(d, 50, label, pause, cold)
        res[label] = f'worked after {f} more failures, {time.time() - t:.0f}s' if n else 'none of 50 worked'
        if n:
            good(d, n, want, rnd)
            res[label] += f', extra restarts ok: {more(d, want, rnd, label)}'
    copy(s, d)
    label = 'b: db compact'
    if compact(d, False):
        n, f = starts(d, LIMIT, label)
        res[label] = f'start worked after {f} failures' if n else 'still stuck'
        if n:
            good(d, n, want, rnd)
            res[label] += f', extra restarts ok: {more(d, want, rnd, label)}'
    else:
        res[label] = 'command failed'
    copy(s, d)
    label = 'c: no-search build'
    n, f = starts(d, LIMIT, label, binary=NOSEARCH)
    if n:
        time.sleep(20)
        good(d, n, want, rnd)
        res[label] = f'worked after {f} failures'
        n, f = starts(d, LIMIT, 'c: back to v2.0.51')
        res[label] += f', back to v2.0.51 after {f} failures' if n else ', back to v2.0.51: STUCK'
        if n:
            good(d, n, want, rnd)
            res[label] += f', extra restarts ok: {more(d, want, rnd, label)}'
    else:
        res[label] = 'still stuck'
    for a, b in res.items():
        say(f'RESULT folder {k} | {a} | {b}')
