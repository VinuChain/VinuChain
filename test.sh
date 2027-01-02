set -u
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq; apt-get install -yqq needrestart >/dev/null 2>&1; dpkg-query -W needrestart
check() {
perl -e 'our %nrconf; do "/etc/needrestart/needrestart.conf"; die "config: $@$!" if $@ || !%nrconf;
  for my $s (@ARGV) { my ($r) = grep { $s =~ /$_/ } keys %{$nrconf{override_rc}};
    print "$s: ", (defined $r && !$nrconf{override_rc}{$r} ? "left alone" : "may be restarted"), "\n" }' \
  vinu-opera.service vinu-validator-v1.service vinu-skandha.service cron.service
}
echo "== before"; check
echo "== install"; bash -c 'set -eu
test ! -e /etc/needrestart/conf.d/vinu.conf
base64 -w0 vinu.conf | base64 -d > /tmp/vinu.conf
perl -c /tmp/vinu.conf          # must say "syntax OK"
install -o root -g root -m 0644 /tmp/vinu.conf /etc/needrestart/conf.d/vinu.conf
rm /tmp/vinu.conf
sha256sum /etc/needrestart/conf.d/vinu.conf   # must match the file in this repo
'; sha256sum vinu.conf; ls -l /etc/needrestart/conf.d
echo "== after"; check
needrestart -r l -l | head -20
echo "== second install must stop"; bash -c 'set -eu
test ! -e /etc/needrestart/conf.d/vinu.conf
base64 -w0 vinu.conf | base64 -d > /tmp/vinu.conf
perl -c /tmp/vinu.conf          # must say "syntax OK"
install -o root -g root -m 0644 /tmp/vinu.conf /etc/needrestart/conf.d/vinu.conf
rm /tmp/vinu.conf
sha256sum /etc/needrestart/conf.d/vinu.conf   # must match the file in this repo
'; echo "exit $?"
rm /etc/needrestart/conf.d/vinu.conf
echo "== undone"; check
