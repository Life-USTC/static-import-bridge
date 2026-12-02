#!/bin/sh
set -eu
if [ "$(id -u)" -ne 0 ]; then
  echo "install.sh must run as root" >&2
  exit 1
fi
source_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
config_dir=/etc/life-ustc-static-import

docker compose version >/dev/null
install -d -m 750 "$config_dir"
for name in webhook importer; do
  if [ ! -f "$config_dir/$name.env" ]; then
    install -m 600 /dev/null "$config_dir/$name.env"
  fi
done
install -m 644 "$source_dir/compose.yml" "$config_dir/compose.yml"
install -m 644 "$source_dir/update.py" "$config_dir/update.py"
for unit in static-import.service static-import-update.service static-import-update.timer; do
  install -m 644 "$source_dir/$unit" "/etc/systemd/system/$unit"
done
systemctl daemon-reload
systemctl enable static-import.service static-import-update.timer
printf '%s\n' 'Configure both env files, then run: systemctl start static-import.service static-import-update.timer'
