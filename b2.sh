systemctl is-active "$U"     # must print inactive
if sudo fuser "$L"; then echo "STILL IN USE"; else echo free; fi
