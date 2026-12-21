#!/bin/sh
set -eu

if [ "$(id -u)" -ne 0 ]; then
	printf '%s\n' "Run this installer as root." >&2
	exit 1
fi

start_service=false
if [ "$#" -eq 2 ] && [ "$1" = "--start" ]; then
	start_service=true
	binary=$2
elif [ "$#" -eq 1 ]; then
	binary=$1
else
	printf '%s\n' "Usage: install-systemd.sh [--start] /path/to/tgbot-binary" >&2
	exit 2
fi
if [ ! -f "$binary" ] || [ ! -x "$binary" ]; then
	printf '%s\n' "The Tgbot binary must exist and be executable." >&2
	exit 1
fi
if ! command -v systemctl >/dev/null 2>&1; then
	printf '%s\n' "systemctl is required for this installer." >&2
	exit 1
fi

if ! getent passwd tgbot >/dev/null 2>&1; then
	useradd --system --home-dir /var/lib/tgbot --create-home --shell /usr/sbin/nologin tgbot
fi
getent group tgbot >/dev/null 2>&1 || groupadd --system tgbot
usermod -g tgbot tgbot

install -d -o tgbot -g tgbot -m 0700 /var/lib/tgbot /var/lib/tgbot/data
install -d -o root -g tgbot -m 0750 /etc/tgbot
install -d -o root -g root -m 0755 /usr/local/bin
install -d -o root -g root -m 0755 /srv/projects
install -m 0755 "$binary" /usr/local/bin/tgbot

if [ ! -e /etc/tgbot/bots.json ]; then
	install -o root -g tgbot -m 0640 "$(dirname "$0")/../config/bots.example.json" /etc/tgbot/bots.json
fi
install -o root -g root -m 0644 "$(dirname "$0")/../deploy/tgbot.service" /etc/systemd/system/tgbot.service

systemctl daemon-reload
systemctl enable tgbot

if [ "$start_service" = true ]; then
	systemctl start tgbot
	cat <<'NOTICE'
Tgbot is installed, enabled, and running with an empty Bot registry. Install
and authenticate the selected Provider CLI as the tgbot user, then complete
Telegram account and Manager Bot setup before creating the first project Bot.
See INSTALL.md for the full sequence.
NOTICE
else
	cat <<'NOTICE'
Tgbot is installed and enabled. It has not been started. Authenticate the
provider CLI as the tgbot user, then run Telegram account setup and create at
least one project Bot. See INSTALL.md for the full sequence. Start the service
after setup with:

    systemctl start tgbot
NOTICE
fi
