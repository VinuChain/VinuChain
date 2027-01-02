set -u
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq; apt-get install -yqq needrestart hello unattended-upgrades >/dev/null 2>&1; dpkg-query -W needrestart
cat /etc/apt/apt.conf.d/99needrestart; grep -v '^#' /usr/lib/needrestart/apt-pinvoke
L=/usr/lib/x86_64-linux-gnu
echo 'int zz(void){return 1;}' >/tmp/z.c; echo '#include <unistd.h>
int zz(void);int main(){for(;;)sleep(zz());}' >/tmp/m.c
gcc -shared -fPIC -o $L/libzz.so /tmp/z.c; gcc -o /usr/local/bin/zzd /tmp/m.c -L$L -lzz
U="vinu-opera vinu-validator-v1 vinu-skandha other-test"
for u in $U; do printf '[Unit]\nDescription=%s\n[Service]\nExecStart=/usr/local/bin/zzd\nRestart=always\n[Install]\nWantedBy=multi-user.target\n' $u >/etc/systemd/system/$u.service; done
systemctl daemon-reload
pids() { for u in $U; do printf '%s=%s ' $u "$(systemctl show -p MainPID --value $u)"; done; echo; }
fresh() { systemctl restart $U; sleep 1; cp $L/libzz.so $L/libzz.new; mv $L/libzz.new $L/libzz.so; }
round() {
  echo "=== $1"; fresh; echo "before: $(pids)"
  echo "-- list"; needrestart -b -r l 2>&1 | grep -E 'vinu|other-test|KSTA'; echo "-- list, normal view"; needrestart -r l -l 2>&1 | grep -E 'vinu|other-test|Restart|defer|restart'
  echo "-- package install as the nightly job does it"; apt-get install -y --reinstall hello 2>&1 | grep -E 'vinu|other-test|Restart|restart|defer|Setting up'; sleep 1; echo "after install: $(pids)"
  echo "-- automatic mode"; needrestart -r a -l 2>&1 | grep -E 'vinu|other-test|Restart|defer|restart'; sleep 1; echo "after automatic: $(pids)"
}
round "WITHOUT the file"
install -m 0644 vinu.conf /etc/needrestart/conf.d/vinu.conf; perl -c /etc/needrestart/conf.d/vinu.conf
round "WITH the file"
echo "-- does apt still upgrade other packages?"; apt-get -s upgrade | tail -1; unattended-upgrade --dry-run -v 2>&1 | tail -4; echo "exit $?"
rm /etc/needrestart/conf.d/vinu.conf
round "file removed again"
