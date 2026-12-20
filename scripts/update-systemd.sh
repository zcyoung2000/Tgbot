#!/bin/sh
set -eu

if [ "$(id -u)" -ne 0 ]; then
	printf '%s\n' "Run this updater as root." >&2
	exit 1
fi

if [ "$#" -ne 1 ]; then
	printf '%s\n' "Usage: update-systemd.sh /path/to/new-tgbot-binary" >&2
	exit 2
fi

binary=$1
if [ ! -f "$binary" ] || [ ! -x "$binary" ]; then
	printf '%s\n' "The replacement binary must exist and be executable." >&2
	exit 1
fi
if ! command -v systemctl >/dev/null 2>&1; then
	printf '%s\n' "systemctl is required for this updater." >&2
	exit 1
fi
if [ ! -x /usr/local/bin/tgbot ]; then
	printf '%s\n' "Tgbot is not installed at /usr/local/bin/tgbot." >&2
	exit 1
fi

was_active=false
if systemctl is-active --quiet tgbot; then
	was_active=true
	systemctl stop tgbot
fi

backup=/usr/local/bin/.tgbot.backup.$$
replacement=/usr/local/bin/.tgbot.new.$$
cp -p /usr/local/bin/tgbot "$backup"
if ! install -m 0755 "$binary" "$replacement"; then
	if [ "$was_active" = true ]; then systemctl start tgbot; fi
	rm -f "$backup" "$replacement"
	exit 1
fi
mv -f "$replacement" /usr/local/bin/tgbot

if [ "$was_active" = true ]; then
	if systemctl start tgbot; then
		rm -f "$backup"
		printf '%s\n' "Tgbot updated and restarted successfully."
		exit 0
	fi
	mv -f "$backup" /usr/local/bin/tgbot
	systemctl start tgbot || true
	printf '%s\n' "The new binary failed to start. The previous binary was restored." >&2
	exit 1
fi

rm -f "$backup"
printf '%s\n' "Tgbot binary updated. The service was inactive and remains inactive."
