# Installation and deployment

Tgbot runs on a Linux systemd host or as a macOS user LaunchAgent. The service uses Telegram long polling and makes outbound requests to Telegram and the selected Provider. A public IP address or inbound port is not required. The host needs outbound HTTPS access to those services.

Provider CLIs are separate programs. Install the selected CLI and authenticate it as the operating-system user that runs Tgbot. Supported providers are Codex, Claude Code, CodeBuddy, Pi, and Antigravity.

CodeBuddy Code can be installed with `npm install -g @tencent-ai/codebuddy-code`. Run `codebuddy` as the Tgbot service account and complete `/login` once in its interactive CLI. CodeBuddy has no non-interactive authentication-status command, so Tgbot detects login failures when the first task runs. For a test profile on macOS, log in separately because it uses an isolated `CODEBUDDY_CONFIG_DIR`. Start the login flow for that profile with `CODEBUDDY_CONFIG_DIR="$HOME/Library/Application Support/Tgbot/test-home/.codebuddy" codebuddy`, then enter `/login`.

## Linux with a systemd user service

On a Linux systemd host with amd64 or arm64, install the latest published release as the current account:

~~~sh
curl -fsSL https://raw.githubusercontent.com/zcyoung2000/Tgbot/master/scripts/install-linux.sh | sh
~~~

The installer verifies the release bundle with SHA-256 and installs Tgbot under ~/.local. It creates a private configuration and data directory, then enables and starts tgbot.service through systemctl --user. It requires curl or wget, tar, sha256sum, getent, install, and a running systemd user manager. The repository needs a published tgbot-v* GitHub Release for the installer to download.

Tgbot runs as the account that invoked the installer. Install and authenticate the chosen Provider CLI with that same account. The service PATH includes ~/.local/bin, ~/bin, /usr/local/bin, and standard system directories. Set up the provider's normal login before creating a Bot.

To connect multiple Antigravity Google accounts, use the installed agy CLI with the Tgbot profile. Each named account is stored in a private, separate GEMINI_HOME and can be selected later from each Bot's Provider menu:

~~~sh
tgbot agy --config "$HOME/.local/share/tgbot/bots.json" add work
tgbot agy --config "$HOME/.local/share/tgbot/bots.json" add personal
tgbot agy --config "$HOME/.local/share/tgbot/bots.json" list
~~~

Each add command runs Google's official agy login --no-browser sign-in flow in the terminal. If sign-in needs to be repeated, run tgbot agy --config "$HOME/.local/share/tgbot/bots.json" login work. The CLI default option in the Provider menu uses the agy login already available to the Tgbot service account. Bot account selection, model, and ACP conversation session are stored separately for each Bot.

The installer starts the supervisor with an empty Bot registry. Complete Telegram account and Manager Bot setup in an interactive terminal, then create the first Bot. Login accepts a Telegram API application note or TGBOT_API_ID and TGBOT_API_HASH. For a headless host, scan the QR shown in the SSH terminal or use --phone.

~~~sh
export PATH="$HOME/.local/bin:$PATH"
tgbot login --config "$HOME/.local/share/tgbot/bots.json" --app-file "/path/to/Telegram API.md"
tgbot manager --config "$HOME/.local/share/tgbot/bots.json"
mkdir -p "$HOME/projects/project-dev"
tgbot create \
  --config "$HOME/.local/share/tgbot/bots.json" \
  --bot project-dev \
  --name "Project Dev" \
  --username project_dev_bot \
  --provider codex \
  --workspace "$HOME/projects/project-dev"
~~~

The Manager Bot must already have Bot Management Mode enabled. tgbot manager prompts for its token without echoing it. The running supervisor reloads after the first Bot is created. Bot tokens and account credentials are encrypted in ~/.local/share/tgbot/data. Keep this directory private and include it in backups. Tgbot needs write access to each configured workspace.

Check the service and follow logs with:

~~~sh
systemctl --user status tgbot
journalctl --user -u tgbot -f
~~~

Update Tgbot from the latest published release with:

~~~sh
tgbot self-update
~~~

The updater selects the release for the server architecture, verifies its SHA-256 checksum, and restores the previous binary if the restarted user service fails its start check. `tgbot update --bot <id> ...` is strictly for updating project Bot settings.

Check overall installation and provider health with:

~~~sh
tgbot doctor --config "$HOME/.local/share/tgbot/bots.json"
~~~

Manage any registered Bot's private stdio MCP servers locally with:

~~~sh
tgbot mcp --config "$HOME/.local/share/tgbot/bots.json" list --bot project-dev
tgbot mcp --config "$HOME/.local/share/tgbot/bots.json" add --bot project-dev --name fs --command npx --arg -y
tgbot mcp --config "$HOME/.local/share/tgbot/bots.json" delete --bot project-dev fs
~~~

Remove a named Antigravity account with `tgbot agy --config "$HOME/.local/share/tgbot/bots.json" remove work` (Bots using it automatically fall back to `CLI default`).

## Telegram Mini App Dashboard

The embedded, minimal, zero-emoji Telegram Mini App HTTP server is **enabled by default** and listens on `127.0.0.1:8765`. Add an optional `webApp` block to `bots.json` (or set `TGBOT_WEBAPP_ENABLED`, `TGBOT_WEBAPP_LISTEN`, `TGBOT_WEBAPP_PUBLIC_URL`, and `TGBOT_WEBAPP_MENU_BUTTON=1`) to customize or disable it:

~~~json
{
  "dataDir": "/var/lib/tgbot/data",
  "webApp": {
    "listen": "127.0.0.1:8765",
    "publicUrl": "https://tgbot.example.ts.net",
    "menuButton": false
  },
  "bots": []
}
~~~

Set `"webApp": {"enabled": false}` (or `"listen": "off"`, or `TGBOT_WEBAPP_ENABLED=0`) to disable the HTTP server completely. On macOS dual-profile installs, `scripts/install-macos.py` configures the `test` profile on `127.0.0.1:8766` so it does not collide with `production` on `127.0.0.1:8765`.

Expose `127.0.0.1:8765` over HTTPS using one of:

- **Tailscale Serve (private, recommended)**: `tailscale serve --bg http://127.0.0.1:8765`
- **Cloudflare Tunnel**: `cloudflared tunnel --url http://127.0.0.1:8765`
- **Caddy**: `tgbot.example.com { reverse_proxy 127.0.0.1:8765 }`

Once `publicUrl` is set, run `/panel` or open `/menu` inside each Bot's private chat to launch the Mini App. All API calls verify Telegram's HMAC-SHA256 `initData` signature against the Bot token and enforce owner-only access (plus Manager-only access for multi-Bot control, global Skills, and Doctor).

The service starts with the current user manager. If the host does not enable systemd lingering for your account, the service may stop after your final login session and will not start at boot. Enabling linger is a one-time host administrator setting. The Tgbot installation and routine updates do not require sudo.

### Existing system-wide installations

The older system service installer remains available for hosts where an administrator deliberately manages Tgbot under /usr/local/bin and /etc/systemd/system. That deployment uses a dedicated tgbot system account and requires root for installation and updates. Run scripts/install-systemd.sh and scripts/update-systemd.sh from a source checkout as documented by their usage messages. A system-wide installation can update with sudo /usr/local/bin/tgbot self-update.

For a source build, Go 1.26 or later is required. Build for the server architecture from the repository root with CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o dist/tgbot-linux-amd64 ./cmd/tgbot. Use GOARCH=arm64 for an ARM64 host.

## macOS

The macOS installer builds a CGO-free binary for the current Mac and installs a LaunchAgent for the logged-in user. It supports separate production and test profiles.

~~~sh
TGBOT_GO=/opt/homebrew/bin/go python3 scripts/install-macos.py production
TGBOT_GO=/opt/homebrew/bin/go python3 scripts/install-macos.py test
~~~

Use tgbot-production and tgbot-test to manage the instances. Each profile has a separate binary, Bot registry, credential vault, data directory, workspace root, logs, and LaunchAgent. See the production and test instance section in [README.md](README.md#separate-production-and-test-instances-on-macos) for account setup and profile details.

After logging in to a profile's Telegram account, inspect and configure a project's Agent Manager role with that profile's wrapper:

~~~sh
tgbot-test list
tgbot-test show --bot project-id
tgbot-test update --bot project-id --manager
tgbot-test update --bot project-id --no-manager
~~~

Use `tgbot-production` in place of `tgbot-test` for production. The `manager` command configures the profile's BotFather Management Mode credential, while `--manager` grants one project Bot the Agent Manager tools.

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
