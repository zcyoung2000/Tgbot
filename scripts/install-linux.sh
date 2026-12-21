#!/bin/sh
set -eu

repository=https://github.com/zcyoung2000/Tgbot
release_base=$repository/releases/latest/download

if [ "$(id -u)" -eq 0 ]; then
	printf '%s\n' "Run this installer as the regular account that will own and run Tgbot. Do not use sudo." >&2
	exit 1
fi

if ! command -v systemctl >/dev/null 2>&1 || ! command -v getent >/dev/null 2>&1; then
	printf '%s\n' "systemctl and getent are required for this Linux installer." >&2
	exit 1
fi
if [ ! -d /run/systemd/system ] || ! systemctl --user show-environment >/dev/null 2>&1; then
	printf '%s\n' "A running systemd user manager is required. Log in through a normal user session and retry." >&2
	exit 1
fi

for utility in awk install tar sha256sum sed; do
	if ! command -v "$utility" >/dev/null 2>&1; then
		printf 'Required command not found: %s\n' "$utility" >&2
		exit 1
	fi
done

case $(uname -m) in
	x86_64 | amd64)
		architecture=amd64
		;;
	aarch64 | arm64)
		architecture=arm64
		;;
	*)
		printf 'Unsupported Linux architecture: %s\n' "$(uname -m)" >&2
		exit 1
		;;
esac

archive=tgbot-linux-$architecture.tar.gz
workdir=$(mktemp -d)
trap 'rm -rf "$workdir"' 0
trap 'exit 1' HUP INT TERM

download() {
	url=$1
	destination=$2
	if command -v curl >/dev/null 2>&1; then
		curl --fail --location --silent --show-error --retry 3 --retry-delay 1 --output "$destination" "$url"
	else
		wget --quiet --tries=3 --output-document="$destination" "$url"
	fi
}

if ! command -v curl >/dev/null 2>&1 && ! command -v wget >/dev/null 2>&1; then
	printf '%s\n' "Install curl or wget and run this command again." >&2
	exit 1
fi

user_home=$(getent passwd "$(id -u)" | awk -F: 'NR == 1 { print $6 }')
if [ -z "$user_home" ] || [ ! -d "$user_home" ]; then
	printf '%s\n' "Could not determine the home directory for the current Linux account." >&2
	exit 1
fi
export HOME=$user_home
profile_dir=$HOME/.local/share/tgbot
binary_path=$HOME/.local/bin/tgbot
service_dir=$HOME/.config/systemd/user

if ! command -v tar >/dev/null 2>&1 || ! command -v sha256sum >/dev/null 2>&1; then
	printf '%s\n' "Install tar and sha256sum and run this command again." >&2
	exit 1
fi

if ! download "$release_base/$archive" "$workdir/$archive"; then
	cat >&2 <<'ERROR'
Could not download the Linux release bundle. Check that Tgbot has a published
GitHub Release with a Linux bundle for this architecture, then try again.
ERROR
	exit 1
fi
if ! download "$release_base/SHA256SUMS" "$workdir/SHA256SUMS"; then
	printf '%s\n' "Could not download the release checksums." >&2
	exit 1
fi

if ! awk -v asset="$archive" '$2 == asset { print; found = 1 } END { if (!found) exit 1 }' \
	"$workdir/SHA256SUMS" > "$workdir/checksum"; then
	printf 'No checksum entry found for %s.\n' "$archive" >&2
	exit 1
fi
(cd "$workdir" && sha256sum --check checksum)

if ! tar -tzf "$workdir/$archive" > "$workdir/contents"; then
	printf '%s\n' "The Linux release bundle is not a valid tar archive." >&2
	exit 1
fi
if ! awk '
	$0 != "tgbot" && $0 != "config/bots.example.json" &&
	$0 != "deploy/tgbot.service" && $0 != "scripts/install-systemd.sh" &&
	$0 != "scripts/update-systemd.sh" && $0 != "deploy/tgbot-user.service" &&
	$0 != "scripts/update-user.sh" { exit 1 }
	seen[$0]++ { exit 1 }
	END { if (NR != 7) exit 1 }
' "$workdir/contents"; then
	printf '%s\n' "The Linux release bundle has an unexpected file layout." >&2
	exit 1
fi

mkdir -p "$workdir/package"
tar -xzf "$workdir/$archive" -C "$workdir/package"
install -d -m 0700 "$profile_dir" "$profile_dir/data" "$service_dir"
install -d -m 0755 "$HOME/.local/bin"

config_path=$profile_dir/bots.json
if [ ! -e "$config_path" ]; then
	json_data_dir=$(printf '%s' "$profile_dir/data" | sed 's/\\/\\\\/g; s/"/\\"/g')
	config_tmp=$profile_dir/.bots.json.$$
	(
		umask 077
		cat > "$config_tmp" <<CONFIG
{
  "dataDir": "$json_data_dir",
  "bots": []
}
CONFIG
	)
	mv "$config_tmp" "$config_path"
fi

if ! "$workdir/package/tgbot" list --config "$config_path" >/dev/null; then
	printf 'The existing Tgbot configuration at %s is invalid or belongs to another profile.\n' "$config_path" >&2
	exit 1
fi

if systemctl --user is-active --quiet tgbot.service; then
	systemctl --user stop tgbot.service
fi
install -m 0755 "$workdir/package/tgbot" "$binary_path"
install -m 0600 "$workdir/package/deploy/tgbot-user.service" "$service_dir/tgbot.service"

systemctl --user daemon-reload
systemctl --user enable --now tgbot.service

cat <<'NEXT_STEPS'

Tgbot is installed and running as the current Linux user. It is not running
with root privileges. Provider CLI login and Telegram setup use this account.
See INSTALL.md for the setup commands.
NEXT_STEPS

if command -v loginctl >/dev/null 2>&1 &&
	[ "$(loginctl show-user "$(id -un)" --property=Linger --value 2>/dev/null || true)" != yes ]; then
	cat <<'LINGER'

This host has not enabled systemd lingering for the current account. The
service may stop after the last login session ends and will not start at boot.
LINGER
fi
