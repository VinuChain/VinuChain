set -x; exec 2>&1
D=/home/runner/VinuChain/build; mkdir -p $D; cd $D
gh release download v2.0.51-elemont -R VinuChain/VinuChain -p '*linux-amd64*' -D /tmp/rel || gh release view v2.0.51-elemont -R VinuChain/VinuChain --json assets -q '.assets[].name'
ls -l /tmp/rel; f=$(ls /tmp/rel/* | grep -vE 'sha|txt|asc' | head -1); case $f in *.tar.gz) tar xzf $f -C /tmp/rel; f=$(find /tmp/rel -type f -name 'opera*' ! -name '*.gz' | head -1);; esac
install -m755 $f $D/opera; ./opera version | tail -8
sudo tee /etc/systemd/system/vinu-opera.service >/dev/null <<U
[Unit]
StartLimitIntervalSec=600
StartLimitBurst=5
[Service]
User=runner
WorkingDirectory=$D
ExecStart=$D/opera --datadir /home/runner/.opera --fakenet=0/1 --nodiscover --bootnodes= --port 40001
Restart=always
RestartSec=30
U
sudo systemctl daemon-reload; sudo systemctl start vinu-opera; sleep 12; systemctl is-active vinu-opera
U=vinu-opera.service; DIR=/home/runner/VinuChain/build; PRESET=
DATA=/home/runner/.opera            # validator 12 and the bootnode
# DATA=$DIR/datadir                 # validator 36 and the mainnet RPC
# Testnet RPC: DIR=/home/runner/vinu-txtrace/build; DATA=$DIR/datadir; PRESET=--db.preset=ldb-1
# V1–V4: U=vinu-validator-v<N>.service; DIR=/home/runner/vinu-testnet-prod/vinu-blockchain/build
#        DATA=$DIR/datadir/datadir_opera<N>
echo "##### a unit that gave up: failed"
sudo systemctl stop $U; sudo mv $DATA $DATA.x; sudo touch $DATA; for i in 1 2 3 4 5 6; do sudo systemctl start $U; sleep 0.7; sudo systemctl stop $U; done; sudo systemctl start $U; systemctl is-active $U; sudo rm $DATA; sudo mv $DATA.x $DATA
echo "##### the real steps"
sudo systemctl stop "$U"; sudo systemctl reset-failed "$U"
systemctl is-active "$U"     # must be inactive
L="$DATA/chaindata/leveldb-fsh/main/LOCK"
if ! sudo test -f "$L"; then echo "WRONG DATA PATH"; elif sudo fuser "$L"; then echo "STILL IN USE"; else echo free; fi
sudo systemd-run --unit=vinu-compact --remain-after-exit --uid=runner --gid=runner \
  -p WorkingDirectory="$DIR" -p LimitNOFILE=65536 "$DIR/opera" --datadir "$DATA" $PRESET db compact
sudo journalctl -n3 --no-pager -qu vinu-compact        # Ctrl-C only stops the display
sleep 5
systemctl show vinu-compact -p SubState,Result,ExecMainStatus
sudo systemctl stop vinu-compact; sudo systemctl reset-failed vinu-compact 2>/dev/null
sudo systemctl start "$U"
sleep 10
systemctl show "$U" -p NRestarts,SubState
