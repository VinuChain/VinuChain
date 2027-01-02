exec 2>&1; R=$PWD; cd /
gh release download v2.0.51-elemont -R VinuChain/VinuChain -p '*linux-amd64*' -D /tmp/rel
f=$(ls /tmp/rel/* | grep -vE 'sha|txt|asc' | head -1); case $f in *.tar.gz) tar xzf $f -C /tmp/rel; f=$(find /tmp/rel -type f -name 'opera*' ! -name '*.gz' | head -1);; esac
id ubuntu 2>/dev/null || sudo useradd -m -s /bin/bash ubuntu; sudo chmod 755 /home/ubuntu
kill_log() { sudo journalctl -u $1 --no-pager -o cat --since "$2" | grep -iE 'main process|stopp|started|failed with' | tail -6; }
unit() { # unit, folder, data, extra
  sudo -u ubuntu mkdir -p "$2"; sudo install -o ubuntu -m755 $f "$2/opera"
  sudo tee /etc/systemd/system/$1 >/dev/null <<U
[Unit]
StartLimitIntervalSec=600
StartLimitBurst=5
[Service]
User=ubuntu
WorkingDirectory=$2
ExecStart=$2/opera --datadir $3 $4 --fakenet=0/1 --nodiscover --bootnodes= --port 40001
Restart=always
RestartSec=30
U
  sudo systemctl daemon-reload; sudo systemctl start $1; sleep 8; echo "$1 $(systemctl is-active $1)"; }
step1() { sed "s/^NODE=.*/NODE=$1/" $R/b1.sh > /tmp/b1.sh; . /tmp/b1.sh; }
waitrun() { for i in $(seq 60); do . $R/b4.sh > /tmp/o; grep -q SubState=running /tmp/o || break; sleep 1; done; cat /tmp/o | tr '\n' ' '; echo; }
clear_() { sudo systemctl stop vinu-compact; sudo systemctl reset-failed vinu-compact; }
B=/home/ubuntu/VinuChain/build; T=/home/ubuntu/vinu-testnet-prod/vinu-blockchain/build; X=/home/ubuntu/vinu-txtrace/build
full() { # node, host
  echo "######## $1"; sudo hostname $2; NEED0=1; step1 $1
  echo "-- step 2"; . $R/stop.sh; sudo systemctl stop $U; . $R/b2.sh; echo "-- step 3"; . $R/b3.sh; echo "-- step 4"; waitrun
  echo "-- step 5"; . $R/b5.sh; sleep 9; systemctl show "$U" -p NRestarts,SubState | tr '\n' ' '; echo "root files: $(sudo find $DATA -user root | wc -l)"; sudo systemctl stop $U; }
df -BG / | tail -1
unit vinu-opera.service $B /home/ubuntu/.opera; full val12 ns516213
full bootnode ns309803
echo "######## wrong names"; step1 val13; step1 val36; step1 val1; sudo hostname ip-10-0-135-30; step1 val36; sudo hostname ip-10-0-150-6; step1 val1
unit vinu-opera.service $B ./datadir; full val36 ip-10-0-135-30; full mainnet-rpc ip-10-0-142-137
unit vinu-opera.service $X $X/datadir --db.preset=ldb-1; full testnet-rpc ip-10-0-130-51
unit vinu-validator-v1.service $T ./datadir/datadir_opera1; full val1 ip-10-0-150-6
echo "######## node still runs"; sudo hostname ip-10-0-150-6; step1 val1; sudo systemctl start $U; sleep 8
sed '/systemctl stop/d' $R/b2.sh > /tmp/b2.sh; . /tmp/b2.sh; . $R/b3.sh; waitrun; . $R/b6.sh; clear_; . $R/b2.sh
echo "######## the disk guard's kill"; . $R/b3.sh; for i in $(seq 200); do pgrep -u ubuntu -f 'opera .*--datadir' >/dev/null && break; sleep 0.01; done; sudo pkill -SIGTERM -f 'opera .*--datadir'; sleep 1; waitrun; . $R/b6.sh; echo "-- never cleared, run again:"; . $R/b3.sh; clear_; echo "-- no run:"; waitrun; . $R/b3.sh; waitrun; clear_
echo "######## wrong preset"; PRESET=--db.preset=pbl-1; . $R/b3.sh; waitrun; . $R/b6.sh; clear_
echo "######## wrong data"; PRESET=; D0=$DATA; DATA=$DATA/none; . $R/b3.sh; waitrun; . $R/b6.sh; clear_; DATA=$D0
echo "######## too little space, no fuser"; sed 's/NEED=12/NEED=99999/' $R/b1.sh | sed 's/^NODE=.*/NODE=val1/' > /tmp/b1.sh; . /tmp/b1.sh; p=$(command -v fuser); sudo mv $p $p.x; step1 val1; sudo mv $p.x $p; hash -r; step1 val1
echo "######## a new shell without step 1"; (unset U DIR DATA PRESET L; . $R/b3.sh; waitrun; . $R/b6.sh); clear_
echo "######## stop between two tries"
cat > /tmp/fail.sh <<'F'
#!/bin/bash
echo "start $(date +%T.%N)" >> /tmp/fail.log; sleep 3; echo "ended by itself" >> /tmp/fail.log; exit 1
F
chmod 755 /tmp/fail.sh
for w in 1 4 9 14; do sudo rm -f /tmp/fail.log
sudo tee /etc/systemd/system/ztest$w.service >/dev/null <<U
[Unit]
StartLimitIntervalSec=600
StartLimitBurst=5
[Service]
ExecStart=/tmp/fail.sh
Restart=always
RestartSec=5
KillSignal=SIGINT
U
sudo systemctl daemon-reload; U=ztest$w.service; sudo systemctl start $U; sleep $w; echo "-- after ${w}s, state $(systemctl show $U -p SubState --value)"; . $R/stop.sh
echo "starts $(grep -c ^start /tmp/fail.log), ended by themselves $(grep -c itself /tmp/fail.log)"; sleep 6; echo "6 s later: starts $(grep -c ^start /tmp/fail.log), $(systemctl is-active $U)"; done
echo "-- given up"; sudo sed -i 's/RestartSec=5/RestartSec=0/; s/StartLimitBurst=5/StartLimitBurst=2/' /etc/systemd/system/ztest1.service; sudo systemctl daemon-reload; U=ztest1.service; sudo systemctl start $U; sleep 9; systemctl show $U -p SubState --value; . $R/stop.sh
echo "-- a healthy node is left alone"; sudo hostname ip-10-0-150-6; step1 val1; sudo systemctl start $U; sleep 3; time . $R/stop.sh; systemctl is-active $U
exit 0
