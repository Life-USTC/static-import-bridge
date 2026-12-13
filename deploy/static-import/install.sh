#!/bin/sh
set -eu
if [ "$(id -u)" -ne 0 ]; then
  echo "install.sh must run as root" >&2
  exit 1
fi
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
default_image=ghcr.io/life-ustc/static-import-bridge:main
pin="$config_dir/image.env"
image=${STATIC_IMPORT_IMAGE:-}
if [ -z "$image" ] && [ -f "$pin" ]; then
  image=$(sed -n 's/^STATIC_IMPORT_IMAGE=//p' "$pin")
fi
image=${image:-$default_image}
stage=$(mktemp -d "$config_dir/install.XXXXXX")
container=
cleanup() {
  if [ -n "$container" ]; then docker rm "$container" >/dev/null; fi
  rm -rf "$stage"
}
trap cleanup EXIT
docker pull "$image"
container=$(docker create --entrypoint /bin/true "$image")
docker cp "$container:/usr/share/static-import/." "$stage/"
docker cp "$container:/usr/local/bin/static-import-bridge" "$stage/static-import-bridge"
STATIC_IMPORT_IMAGE="$image" docker compose -f "$stage/compose.yml" config --no-env-resolution --quiet
install -m 755 "$stage/static-import-bridge" "$config_dir/static-import-bridge.new"
mv "$config_dir/static-import-bridge.new" "$config_dir/static-import-bridge"
install -m 644 "$stage/compose.yml" "$config_dir/compose.yml"
for unit in static-import.service static-import-update.service static-import-update.timer; do
  install -m 644 "$stage/$unit" "/etc/systemd/system/$unit"
done
if [ -n "${STATIC_IMPORT_IMAGE:-}" ]; then
  if [ -f "$pin" ]; then
    sed '/^STATIC_IMPORT_IMAGE=/d' "$pin" > "$stage/image.env"
  fi
  printf 'STATIC_IMPORT_IMAGE=%s\n' "$image" >> "$stage/image.env"
  chmod 600 "$stage/image.env"
  mv "$stage/image.env" "$pin"
fi
systemctl daemon-reload
systemctl enable static-import.service static-import-update.timer
printf '%s\n' 'Configure both env files, then run: systemctl start static-import.service static-import-update.timer'
