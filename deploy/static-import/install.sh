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
# Extract the statically linked updater from the same published runtime image.
# Set STATIC_IMPORT_IMAGE explicitly when installing a pinned release.
image=${STATIC_IMPORT_IMAGE:-ghcr.io/life-ustc/static-import-bridge:main}
docker pull "$image"
container=$(docker create --entrypoint /bin/true "$image")
trap 'docker rm "$container" >/dev/null; rm -f "$config_dir/static-import-bridge.new"' EXIT HUP INT TERM
docker cp "$container:/usr/local/bin/static-import-bridge" "$config_dir/static-import-bridge.new"
chown 0:0 "$config_dir/static-import-bridge.new"
chmod 755 "$config_dir/static-import-bridge.new"
mv "$config_dir/static-import-bridge.new" "$config_dir/static-import-bridge"
install -m 644 "$source_dir/compose.yml" "$config_dir/compose.yml"
for unit in static-import.service static-import-update.service static-import-update.timer; do
  install -m 644 "$source_dir/$unit" "/etc/systemd/system/$unit"
done
systemctl daemon-reload
systemctl enable static-import.service static-import-update.timer
printf '%s\n' 'Configure both env files, then run: systemctl start static-import.service static-import-update.timer'
