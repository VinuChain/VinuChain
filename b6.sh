sudo journalctl -u vinu-compact --since=-3h --no-pager | grep -E 'Fatal|panic:|ERROR' | tail -3
