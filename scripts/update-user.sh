#!/bin/sh
set -eu

if [ "$(id -u)" -eq 0 ]; then
	printf '%s\n' "Run the user-service updater as the regular Tgbot account, without sudo." >&2
	exit 1
fi

if [ "$#" -ne 2 ]; then
	printf '%s\n' "Usage: update-user.sh /path/to/new-tgbot-binary /path/to/installed-tgbot" >&2
	exit 2
fi

binary=$1
installed=$2
expected=${HOME:?HOME must be set}/.local/bin/tgbot
if [ "$installed" != "$expected" ]; then
	printf 'This user installation updates %s.\n' "$expected" >&2
	exit 1
fi
if [ ! -f "$binary" ] || [ ! -x "$binary" ] || [ ! -x "$installed" ]; then
	printf '%s\n' "The new and installed Tgbot binaries must exist and be executable." >&2
	exit 1
fi
if ! command -v systemctl >/dev/null 2>&1 || ! systemctl --user show-environment >/dev/null 2>&1; then
	printf '%s\n' "The systemd user manager is unavailable. Log in to the Tgbot account and retry." >&2
	exit 1
fi

was_active=false
if systemctl --user is-active --quiet tgbot.service; then
	was_active=true
fi

backup=$installed.backup.$$
replacement=$installed.new.$$
cp -p "$installed" "$backup"
if ! install -m 0755 "$binary" "$replacement"; then
	rm -f "$backup" "$replacement"
	exit 1
fi

if [ "$was_active" = true ] && ! systemctl --user stop tgbot.service; then
	systemctl --user start tgbot.service || true
	rm -f "$backup" "$replacement"
	printf '%s\n' "Could not stop the Tgbot user service. The installed binary was not changed." >&2
	exit 1
fi
if ! mv -f "$replacement" "$installed"; then
	if [ "$was_active" = true ]; then systemctl --user start tgbot.service || true; fi
	rm -f "$backup" "$replacement"
	printf '%s\n' "Could not replace the Tgbot binary. The installed binary was not changed." >&2
	exit 1
fi

if [ "$was_active" = true ]; then
	if systemctl --user start tgbot.service; then
		attempt=0
		stable=0
		while [ "$attempt" -lt 15 ]; do
			if systemctl --user is-active --quiet tgbot.service; then
				stable=$((stable + 1))
				if [ "$stable" -ge 3 ]; then
					rm -f "$backup"
					printf '%s\n' "Tgbot updated and restarted successfully."
					exit 0
				fi
			else
				stable=0
			fi
			if systemctl --user is-failed --quiet tgbot.service; then
				break
			fi
			sleep 1
			attempt=$((attempt + 1))
		done
	fi
	mv -f "$backup" "$installed"
	systemctl --user start tgbot.service || true
	printf '%s\n' "The new binary failed to start. The previous binary was restored." >&2
	exit 1
fi

rm -f "$backup"
printf '%s\n' "Tgbot binary updated. The user service was inactive and remains inactive."
