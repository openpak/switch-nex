#!/bin/sh
set -eu
d=$(mktemp -d "${TMPDIR:?set TMPDIR}/drain.XXXXXXXX")
trap 'rm -rf "$d"' EXIT
export OPENPAK_SWITCH_IMAGE=example:latest OPENPAK_UNIT_DIR="$d" PATH="$d:$PATH"
printf '%s\n' 'Image=example:latest' '# openpak-ports=23150 23151 23152 23153' > "$d/openpak-switch-example.container"
cat > "$d/podman" <<'STUB'
#!/bin/sh
case "$1" in image) echo new;; inspect) echo old;; esac
STUB
cat > "$d/ss" <<'STUB'
#!/bin/sh
printf '%s\n' "$*" > "$OPENPAK_UNIT_DIR/filter"
case "$STATE" in busy) echo 'established game';; fail) exit 1;; esac
STUB
chmod +x "$d/podman" "$d/ss"
script=$(dirname "$0")/drain-update.sh
STATE=idle sh "$script" --dry-run | grep 'idle, would update'
grep -F 'sport = :23150 or sport = :23151 or sport = :23153' "$d/filter"
if grep -q 23152 "$d/filter";then exit 1;fi
STATE=busy sh "$script" --dry-run | grep '1 connection(s), deferred'
STATE=fail sh "$script" --dry-run | grep 'connection check failed, deferred'
overrides="$d/openpak-switch-example.container.d"
mkdir "$overrides"
printf '%s\n' '[Container]' 'Image=localhost/pilot:latest' > "$overrides/90-image.conf"
STATE=idle sh "$script" --dry-run | grep 'pinned, skipped'
printf '%s\n' '[Container]' 'Image = example:latest' > "$overrides/99-image.conf"
STATE=idle sh "$script" --dry-run | grep 'idle, would update'
printf '%s\n' '[Container]' 'Image=example:1.0.0' > "$overrides/99-image.conf"
STATE=idle sh "$script" --dry-run | grep 'pinned, skipped'
