NODE=val12   # val12, val36, bootnode, mainnet-rpc, testnet-rpc, val1, val2, val3 or val4
U=vinu-opera.service; DIR=/home/ubuntu/VinuChain/build; DATA=; PRESET=; NEED=0; HOST=
case "$NODE" in
  val12)       HOST=ns516213; DATA=/home/ubuntu/.opera; NEED=55 ;;
  bootnode)    HOST=ns309803; DATA=/home/ubuntu/.opera; NEED=55 ;;
  val36)       HOST=ip-10-0-135-30; DATA=$DIR/datadir; NEED=75 ;;
  mainnet-rpc) HOST=ip-10-0-142-137; DATA=$DIR/datadir; NEED=95 ;;
  testnet-rpc) HOST=ip-10-0-130-51; DIR=/home/ubuntu/vinu-txtrace/build; DATA=$DIR/datadir
               PRESET=--db.preset=ldb-1; NEED=20 ;;
  val[1-4])    HOST=ip-10-0-150-6; U=vinu-validator-v${NODE#val}.service; NEED=12
               DIR=/home/ubuntu/vinu-testnet-prod/vinu-blockchain/build; DATA=$DIR/datadir/datadir_opera${NODE#val} ;;
esac
L="$DATA/chaindata/leveldb-fsh/main/LOCK"
FREE=$(sudo df -BG --output=avail "${DATA:-/}" 2>/dev/null | tail -1 | tr -dc 0-9)
if [ -z "$DATA" ]; then echo "STOP: unknown node $NODE"
elif [ "$(hostname -s)" != "$HOST" ]; then echo "STOP: this is $(hostname -s), not $HOST"
elif ! systemctl cat "$U" >/dev/null 2>&1; then echo "STOP: this server has no $U"
elif ! sudo test -f "$L"; then echo "STOP: no database in $DATA. Check the path."
elif [ "$(sudo stat -c %U "$L")" != ubuntu ]; then echo "STOP: the database does not belong to ubuntu"
elif ! command -v fuser >/dev/null; then echo "STOP: fuser is missing"
elif [ "${FREE:-0}" -lt "$NEED" ]; then echo "STOP: ${FREE:-0} GiB free, needs $NEED"
else echo "ok: $NODE, $U, $DATA"; fi
