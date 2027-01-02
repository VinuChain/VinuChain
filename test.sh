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
echo "== install"
(   # its own shell, so that an error does not close yours
set -eu
if [ -e /etc/needrestart/conf.d/vinu.conf ]; then
  echo "already installed, nothing changed. If this differs from the repo's file, undo it first:"
  sha256sum /etc/needrestart/conf.d/vinu.conf; exit 0
fi
base64 -w0 vinu.conf | base64 -d > /tmp/vinu.conf
perl -c /tmp/vinu.conf          # must say "syntax OK"
install -o root -g root -m 0644 /tmp/vinu.conf /etc/needrestart/conf.d/vinu.conf
rm /tmp/vinu.conf
sha256sum /etc/needrestart/conf.d/vinu.conf   # must match `sha256sum ops/needrestart-vinu.conf`
)
sha256sum vinu.conf
echo "== after"; check
echo "== again"
(   # its own shell, so that an error does not close yours
set -eu
if [ -e /etc/needrestart/conf.d/vinu.conf ]; then
  echo "already installed, nothing changed. If this differs from the repo's file, undo it first:"
  sha256sum /etc/needrestart/conf.d/vinu.conf; exit 0
fi
base64 -w0 vinu.conf | base64 -d > /tmp/vinu.conf
perl -c /tmp/vinu.conf          # must say "syntax OK"
install -o root -g root -m 0644 /tmp/vinu.conf /etc/needrestart/conf.d/vinu.conf
rm /tmp/vinu.conf
sha256sum /etc/needrestart/conf.d/vinu.conf   # must match `sha256sum ops/needrestart-vinu.conf`
)
echo "shell still open"
rm /etc/needrestart/conf.d/vinu.conf
echo "== undone"; check
