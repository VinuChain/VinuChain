import json, os, socket, sys, time

def rpc(method, *params):
    sock = socket.socket(socket.AF_UNIX)
    sock.settimeout(60)
    sock.connect(os.environ["IPC"])
    sock.sendall(json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": list(params)}).encode())
    buf = b""
    while True:
        part = sock.recv(65536)
        if not part:
            sys.exit("rpc %s: closed" % method)
        buf += part
        try:
            out = json.loads(buf)
            break
        except ValueError:
            pass
    sock.close()
    if "error" in out:
        sys.exit("rpc %s: %s" % (method, out["error"]))
    return out["result"]

def addr(n):
    return "0x%040x" % n

cmd = sys.argv[1]
if cmd == "ping":
    rpc("eth_blockNumber")
elif cmd == "block":
    print(int(rpc("eth_blockNumber"), 16))
elif cmd == "state":
    print(sum(int(rpc("eth_getBalance", addr(i), "latest"), 16) for i in range(1, 3001, 7)))
elif cmd == "build":
    # The fake network has already imported the validator key.
    acc = rpc("eth_accounts")[0]
    rpc("personal_unlockAccount", acc, "fakepassword", 0)
    for r in range(15):
        for i in range(1, 201):
            n = r * 200 + i
            rpc("eth_sendTransaction", {"from": acc, "to": addr(n), "value": hex(n), "gas": hex(21000)})
        for _ in range(120):
            if int(rpc("eth_getTransactionCount", acc, "latest"), 16) >= (r + 1) * 200:
                break
            time.sleep(1)
        else:
            sys.exit("round %d not mined" % r)
    print("sent", int(rpc("eth_getTransactionCount", acc, "latest"), 16))
