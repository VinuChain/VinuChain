for i in $(seq 240); do S=$(systemctl show "$U" -p SubState --value); [ "$S" = running ] || break; sleep 0.5; done
if [ "$S" = running ]; then echo "STILL RUNNING: read its log. It may be up."
else sudo systemctl stop "$U"; sudo systemctl reset-failed "$U"; systemctl is-active "$U"; fi   # must print inactive
