# Installation and deployment

Tgbot runs on a Linux systemd host or as a macOS user LaunchAgent. The service uses Telegram long polling and makes outbound requests to Telegram and the selected Provider. A public IP address or inbound port is not required. The host needs outbound HTTPS access to those services.

Provider CLIs are separate programs. Install the selected CLI and authenticate it as the operating-system user that runs Tgbot. Supported providers are Codex, Claude Code, Pi, and Antigravity.

## Linux with systemd

The installer targets a Debian or Ubuntu host with systemd and installs the service as the tgbot user. Build for the server architecture from the repository root. Go 1.26 or later is required.

~~~sh
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o dist/tgbot-linux-amd64 ./cmd/tgbot
sudo scripts/install-systemd.sh dist/tgbot-linux-amd64
~~~

Use GOARCH=arm64 and name the output dist/tgbot-linux-arm64 for an ARM64 host. The installer creates the service account, private data directory, configuration file, systemd unit, and /srv/projects root. It enables the service and leaves it stopped while credentials and the first Bot are configured.

Install and authenticate the chosen Provider CLI for tgbot. The unit searches /var/lib/tgbot/.local/bin, /usr/local/bin, /usr/bin, and /bin. If the CLI is installed elsewhere, add its directory to the PATH in a systemd drop-in.

Create a workspace directory for the project if it will live under /srv/projects.

~~~sh
sudo install -d -o tgbot -g tgbot -m 0750 /srv/projects/project-dev
~~~

Connect the Telegram account used for Bot creation. Run the commands in an interactive terminal as the service user. Login accepts a Telegram API application note or TGBOT_API_ID and TGBOT_API_HASH. For a headless server, the terminal QR can be scanned from the connected SSH session, or use --phone.

~~~sh
sudo -u tgbot -H /usr/local/bin/tgbot login --config /etc/tgbot/bots.json --app-file "/path/to/Telegram API.md"
sudo -u tgbot -H /usr/local/bin/tgbot manager --config /etc/tgbot/bots.json
~~~

The Manager Bot must already have Bot Management Mode enabled in Telegram. The manager command prompts for its token without echoing it. Create the project Bot and start the service.

~~~sh
sudo -u tgbot -H /usr/local/bin/tgbot create \
  --config /etc/tgbot/bots.json \
  --bot project-dev \
  --name "Project Dev" \
  --username project_dev_bot \
  --provider codex \
  --workspace /srv/projects/project-dev
sudo systemctl start tgbot
sudo systemctl status tgbot
~~~

The Bot token and account credentials are stored in the Tgbot data directory, encrypted with a per-user master key. Keep /var/lib/tgbot private and back it up with its ownership and permissions intact. The service needs write access to every configured workspace. The sample unit permits writes under /var/lib/tgbot and /srv/projects.

Follow logs with:

~~~sh
sudo journalctl -u tgbot -f
~~~

Update the binary from a newly built version with:

~~~sh
sudo scripts/update-systemd.sh dist/tgbot-linux-amd64
~~~

The updater restores the previous binary if the restarted service fails its start check.

## macOS

The macOS installer builds a CGO-free binary for the current Mac and installs a LaunchAgent for the logged-in user. It supports separate production and test profiles.

~~~sh
TGBOT_GO=/opt/homebrew/bin/go python3 scripts/install-macos.py production
TGBOT_GO=/opt/homebrew/bin/go python3 scripts/install-macos.py test
~~~

Use tgbot-production and tgbot-test to manage the instances. Each profile has a separate binary, Bot registry, credential vault, data directory, workspace root, logs, and LaunchAgent. See the production and test instance section in [README.md](README.md#separate-production-and-test-instances-on-macos) for account setup and profile details.

## Local development

Run the test suite and static checks with:

~~~sh
go test ./...
go vet ./...
go mod verify
~~~

Build a local executable with:

~~~sh
CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o tgbot ./cmd/tgbot
~~~
