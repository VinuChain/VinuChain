sudo systemd-run --unit=vinu-compact --remain-after-exit --uid=ubuntu --gid=ubuntu \
  -p WorkingDirectory="$DIR" -p LimitNOFILE=65536 "$DIR/opera" --datadir "$DATA" $PRESET db compact
