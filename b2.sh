sudo systemctl stop "$U"; sudo systemctl reset-failed "$U"     # "not loaded" is fine
systemctl is-active "$U"     # must be inactive
if sudo fuser "$L"; then echo "STILL IN USE"; else echo free; fi
