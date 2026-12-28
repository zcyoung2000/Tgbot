# Tgbot

Tgbot is a small Go service for running independent, private, single-lane Telegram project assistants. Each configured Telegram bot owns one workspace, one SQLite database, one memory file, one provider session per provider, and one FIFO task queue. Multiple bot runtimes run independently in one process.

![Tgbot single-Bot architecture](tgbot-bot-design.svg)

Installation and service setup are documented in [INSTALL.md](INSTALL.md).

## Features

- Owner-only private chats, with group messages ignored.
- Durable FIFO jobs keyed by Telegram update ID. Queued work survives restarts. A turn interrupted during execution is recorded and is never replayed automatically.
- New text messages sent while any configured provider is working are delivered to its active turn when the provider's live-session protocol accepts steering. A definite rejection returns the message to the FIFO queue. An uncertain delivery is recorded without automatic replay to avoid running the same instruction twice.
- SQLite transcript, provider cursors, a persisted reply/file outbox with reported token/cost usage, bounded conversation history, and a durable extractive summary of older messages.
- Codex CLI, Claude Code CLI, CodeBuddy CLI, Pi RPC, and Antigravity ACP provider adapters. `/provider` accepts `codex`, `claude`, `codebuddy`, `pi`, and `agy` while retaining bounded application-level history. A clearly rejected native session falls back to a fresh session seeded from that history. Native vendor sessions remain provider-specific. CodeBuddy uses its stream-json headless CLI, MCP config, per-turn usage snapshot, and native resume session.
- Multiple Antigravity Google accounts. Each named account has its own private GEMINI_HOME and Google sign-in. A Bot selects an account from its Provider menu, with model and ACP session state isolated per account. The CLI default account continues to use the service account's existing agy login.
- Telegram document and photo downloads into the bot's private uploads directory. During a task, the Agent can call the tgbot-send <workspace-relative-path> terminal tool to send a workspace file directly to the owner.
- A unified Skill library shared across all Bots, with optional Bot-specific Skills and overrides. Tgbot publishes the merged library into the active Provider's native Skill directory so the Agent can discover Skills through its built-in mechanism.
- Replies use Telegram’s native Rich Message Markdown for tables, headings, lists and code. Local Markdown links embed up to 10 distinct documents in the reply. Split replies show file labels and send the documents together after the text. Each Bot uploads its own private copy to the conversation. If a reply references more than 10 files, Tgbot attaches the first 10 and notes that the rest were omitted.
- /status, /stop, /provider, /model, /queue, /usage, /schedule, /panel, /clear, /reset, /memory, and /voice commands.
- Embedded Telegram Mini App dashboard enabled by default on `127.0.0.1:8765` (Apple-inspired minimal, zero-emoji UI, automatic Telegram `zh`/`en` language support, HMAC-SHA256 `initData` authentication, live SSE activity stream, FTS5 message search, searchable model selector, enhanced schedule builder with `Run Now`, usage charts & budget caps, Memory/Soul revision history & revert, System Prompt preview, Skill toggles & risk warnings, MCP health badges & live Test button, Webhooks management, workspace file preview & send, and Manager multi-bot control & Doctor view). Set `"webApp": {"enabled": false}` or `TGBOT_WEBAPP_ENABLED=0` to disable, and set `webApp.publicUrl` (HTTPS) to expose `/panel` and the Telegram `Dashboard` button.
- Inline Keyboard controls with a Stop button on active progress messages.
- Pluggable voice and audio transcription (`TGBOT_STT_PROVIDER`: `openai`, `whisper-cli`, `mlx_whisper`, or `auto`) and optional outbound TTS voice notes (`TGBOT_TTS_PROVIDER`: `off`, `openai`, `fish`, or `macos`, toggled per bot with `/voice on|off`).
- Persistent scheduled reminders and scheduled Agent tasks (SQLite schema v3) with IANA timezone, DST handling, O(1) interval catch-up, 12h catch-up window, 15s catch-up stagger, 3-failure exponential backoff (`1h -> 4h`), 0-token shell `precheck_cmd`, `silent_if_empty` (`[SILENT]` / `NOTHING_NEW`), `isolated_session` (default on), `remember_last_run`, per-task `model` override, `Run Now`, and per-bot `tgbot-schedule` tool.
- Reliability guards: Loop Guard (`loopGuard` / `TGBOT_LOOP_GUARD`, default steer at 5 consecutive identical failures and stop unattended turns at 20), MCP stdio health probing with auto-isolation (`dataDir/mcp-health.json`, 6h healthy / 30m failed TTL / 3 timeouts), Usage Caps (`usageCaps` / `TGBOT_DAILY_USD_CAP`, `TGBOT_MONTHLY_USD_CAP`, `TGBOT_DAILY_TOKENS_CAP`, `TGBOT_MONTHLY_TOKENS_CAP`, `TGBOT_USAGE_CAP_STOPS`), structured Provider auth/usage-limit/busy-writer error classification, native multimodal image forwarding across Codex/Claude/Pi/Antigravity, and optional Auto Memory Capture (`--auto-memory` / `/memory auto on|off`, default off, with inline Undo).
- Authenticated external Webhooks (`POST /api/webhooks/{botId}/{webhookId}`) verifying HMAC-SHA256 (`X-Tgbot-Signature` / `X-Hub-Signature-256`) or `Authorization: Bearer <secret>` into isolated turns.
- CGO-free builds for Linux and macOS on amd64 and arm64.
- Telegram account and Managed Bot foundations are included for in-product Bot creation. The account session uses MTProto and the Manager Bot obtains each created Bot Token through the official Bot API.

The current process starts healthy bot configurations independently. A bot with a missing token, provider binary, or invalid workspace logs an initialization error and does not block other configured bots.

## Configure

Tgbot manages only project Bots created by the current instance. The configuration file selects a data directory. The encrypted creation registry in that directory supplies all project identities and settings. Use a different data directory for each instance.

Supported provider names are codex, claude, codebuddy, pi, and agy. `antigravity` remains accepted as a configuration alias for `agy`. Install and authenticate the selected provider CLI (codex, claude, codebuddy, pi, or agy) for the operating-system user running Tgbot. CodeBuddy's CLI login is configured interactively with `codebuddy` and `/login`. Each bot's dataDir/bots/<id> directory contains its SQLite database, MEMORY.md, downloaded uploads, and provider session data.

From the repository root, initialize the local profile and start the supervisor. For installed macOS profiles, use the wrappers below.

    go run ./cmd/tgbot login --app-file "/path/to/Telegram API.md"
    go run ./cmd/tgbot manager
    go run ./cmd/tgbot --config config/bots.json --allow-empty

Build the current platform binary with:

    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o tgbot ./cmd/tgbot

The GitHub Actions workflow builds Linux and macOS binaries for amd64 and arm64 when manually triggered. Pushing a tgbot-v* tag publishes binaries, Linux user-service and system-service bundles, and SHA-256 checksums as GitHub Release assets using the repository GITHUB_TOKEN. On Linux, the latest release can be installed with the user-level command in [INSTALL.md](INSTALL.md#linux-with-a-systemd-user-service). Local stripped binaries are about 22–25 MB across the supported platforms.

## Telegram commands

- /status shows the selected provider, model, workspace, active task state, queue depth, outbox count, enabled schedules, turn timeout, and timezone.
- /queue lists the active task and queued jobs with inline cancel buttons. `/queue cancel <job-id>` cancels a queued job directly.
- /usage shows token and cost summaries (`today`, `week`, `month`, `all`, or a combined default view broken down by provider).
- /schedule manages persistent reminders and scheduled Agent tasks (`add reminder|agent`, `list`, `show`, `pause`, `resume`, `run`, `delete`, `runs`, `cancel-run`). Agent turns also receive the self-scoped `tgbot-schedule` tool.
- /voice checks or toggles optional outbound TTS voice replies (`/voice on|off|status`).
- /memory shows the memory file path and auto-capture status. `/memory add <text>` snapshots and appends a durable fact or preference. `/memory auto on|off` toggles optional post-turn memory capture.
- /stop cancels the active provider turn and records it as cancelled.
- A normal text message sent during an active turn is steered into that turn when supported by the selected provider. Messages the provider definitively rejects continue through the FIFO queue.
- /start and /menu open an inline Telegram button menu for Provider, Model (with in-place pagination), Status, Queue, Usage, and Dashboard (when enabled). Progress messages include an inline Stop button.
- /panel opens the Bot's Telegram Mini App dashboard directly (when `webApp.publicUrl` is configured over HTTPS; the local HTTP server itself listens on `127.0.0.1:8765` by default).
- /provider opens the provider selector. /provider <name> still selects a provider directly. The selector only lists installed provider CLIs.
- The Provider selector lists each configured Antigravity account separately as agy · <account name>. /provider agy <account name> selects one directly. Account selection, model override, and native ACP cursor are stored per Bot.
- /model opens the model selector. /model <name> still selects a model directly, and /model default clears that provider's override. Model selections remain separate per provider. Codex and Pi models come from their CLI catalogs, agy models come from ACP session configuration, and CodeBuddy models come from its CLI catalog plus user/project `models.json` definitions and `availableModels` filters. Claude Code has no model-list command, so Tgbot reads its configured availableModels/model settings and accepts a model ID entered by the owner when no list is configured.
- /clear cancels the active turn and queued turns, then clears the transcript, conversation summary, and provider sessions while retaining workspace files and MEMORY.md. /reset also restores MEMORY.md to its initial template. Neither command deletes project files.
- /memory shows the memory file path. /memory add <text> appends a durable fact or preference.
- Global Skills live under `dataDir/skills/<skill-name>/SKILL.md` and are available to every Bot. Bot-specific Skills live under `dataDir/bots/<id>/skills/<skill-name>/SKILL.md`; a Bot-specific Skill with the same name overrides its global version for that Bot. Before each turn, Tgbot links the merged library into `.agents/skills`, `.claude/skills`, and `.codebuddy/skills` in the Bot's workspace. The active Provider discovers Skills through its own native mechanism; Antigravity ACP is given the `.agents/skills` links. Tgbot replaces only its own managed links when publishing an override and preserves project-owned entries. The prompt includes a compact index, and `tgbot-skill list` / `tgbot-skill show <name>` are available as management and direct-read fallbacks. Bot agents can create, update, and delete only their private Skills. Create and update read a complete `SKILL.md` from stdin, for example `printf '%s\n' '---' 'name: summarize' 'description: Summarize decisions' '---' '' '# Summarize' 'Capture decisions and actions.' | tgbot-skill create summarize`. The tool exists only during an active turn.
- A Bot can be enabled as an Agent Manager with `tgbot update --bot <id> --manager`, or disabled with `--no-manager`. Only Agent Managers receive the `tgbot-manager` tool. They can create Tgbot-managed Bots, delete those Bots through BotFather and remove their local Tgbot records, and manage target-Bot MCP servers and Skills. These actions use the Tgbot instance's existing Telegram account and BotFather Manager credentials.
- Agent Managers can add stdio MCP servers to another Bot with `tgbot-manager mcp add <bot-id> --name <name> --command <command> [--arg <arg> ...] [--env KEY=VALUE ...]`. Each target Bot stores its own server definitions in its private data directory. Environment values written as `@env:VARIABLE_NAME` are resolved from the Tgbot service environment when that Bot starts a turn. They can manage global Skills with `tgbot-manager skill global list|add|update|delete [<name>]`, and manage another Bot's private Skills with `tgbot-manager skill list|add|update|delete <bot-id> [<name>]`. Skill add and update read a complete `SKILL.md` document from stdin.
- Agents can call `tgbot-send <workspace-relative-path>` while handling a task. Tgbot sends the file directly to the owner and returns success or a validation error to the Agent. Only regular files under the configured workspace are accepted, symbolic links resolving outside it are rejected, and the Telegram file-size limit is enforced. The tool is exposed to all configured providers through their terminal environment and exists only during the active task.
- A local Unix-socket control interface lists, stops, restarts, and reloads bot profiles.
- A standalone stdio MCP server can list Bots owned by the logged-in Telegram account, send a message directly to a selected Bot, and wait for its reply. It connects to Telegram through the encrypted MTProto user session and works independently of the Tgbot Supervisor.
- On Linux user-service installs, `tgbot self-update` downloads the latest release, verifies its SHA-256 checksum, and replaces the binary under ~/.local/bin with rollback if the service does not start. `tgbot update` is strictly for updating project Bot settings (`--bot <id> ...`).
- `tgbot mcp list|add|delete --bot <id>` manages a Bot's private stdio MCP servers directly from the local CLI (including Manager Bots). `tgbot doctor` checks configuration, vault, locks, supervisor socket, provider CLI auth, Bot workspaces, and STT backend health.
- Voice and audio messages can be transcribed before queuing via `TGBOT_STT_PROVIDER` (`auto`, `off`, `openai`, `whisper-cli`, or `mlx_whisper`), `TGBOT_STT_API_KEY` / `OPENAI_API_KEY`, `TGBOT_STT_BASE_URL`, `TGBOT_STT_MODEL`, and `TGBOT_STT_MODEL_PATH`.

Providers are instructed to use `tgbot-send` to deliver requested files during the task. The legacy TGBOT_FILE: workspace-relative/path final-answer marker is still accepted as a fallback, with up to five marked files attached after the reply.

## In-product Bot creation

Authorize the Telegram account via QR or phone with `tgbot login`. Login, `tgbot list` and its alias `tgbot owned` show only the current instance's registered projects. Telegram Bot Management Mode is used by BotFather to create Telegram Bots and retrieve their tokens. The separate Tgbot Agent Manager switch controls whether an Agent receives cross-Bot management tools.

Run `tgbot manager` to provide an already enabled Telegram Bot Management Mode token through hidden input. Tgbot validates and stores the credential locally for Bot creation and token refresh. Enable the Agent Manager role on a project Bot separately with `tgbot update --bot <id> --manager`. Tgbot leaves the Manager Bot's Telegram settings under the owner's control.

After Telegram confirms `bots.createBot`, Tgbot saves the returned numeric Bot ID, account and Manager ID in `dataDir/credentials/created-projects.enc` before requesting the child token. If that fetch fails, retry with `tgbot refresh --bot <project-id>`. An existing username always blocks creation. If Telegram returns no confirmed ID, Tgbot cannot claim the Bot by name.

On upgrade, static `bots.json` entries and the legacy `projects.enc` stay on disk and are excluded from startup, reload and management. Earlier versions could adopt existing Bots in the creation path, so even a legacy Manager ID cannot establish origin. Importing external Bots is disabled. Local removal also removes the creation record, so use `--control stop` to pause a project temporarily.

Create a managed project bot with `tgbot create --bot project_assistant --name "Project assistant" --username project_assistant_bot --provider codex`. Remove a project from Tgbot with `tgbot delete --bot project_assistant`. This stops its runtime and removes its encrypted registry entry while preserving the workspace and local runtime data. To also permanently delete the Telegram Bot through BotFather, add `--telegram --confirm @project_assistant_bot`. The username must match the registered project and BotFather must confirm deletion before Tgbot removes its local registration.

Manage registered project Bots with `tgbot list` and `tgbot show --bot project_assistant`. Update runtime settings with `tgbot update --bot project_assistant --provider pi --model <model> --soul "Project-specific instructions" --workspace /path/to/project --timezone Asia/Shanghai --turn-timeout 30m`. Update the actual Telegram Bot profile with `--telegram-name`, `--about`, and `--description`. Fields omitted from an update retain their current values. Explicitly pass an empty value such as `--model=""` or `--about=""` to clear a field. Successful updates are saved to the encrypted project registry and applied through the Supervisor.

Telegram account setup, encrypted credential storage, Manager Bot setup, Managed Bot creation, and automatic runtime registration are integrated in the local CLI. The Telegram API application credentials are application identifiers. They are not a user login and cannot replace the one-time account authorization.

Documents and photos are limited to 20 MiB each. Long-running turns refresh their Telegram progress message every second. Replies longer than 32,768 characters split at paragraph, line or Unicode character boundaries. Unsupported media inputs receive an explicit error.

## Operations

See [INSTALL.md](INSTALL.md) for complete Linux and macOS installation steps, including provider login, Telegram account setup, service startup, and updates. The default Linux installer uses the current account and enables a systemd user unit. Configure Provider CLIs and run Tgbot commands as that same account. Keep the data directory private (0700) and use absolute dataDir and workspace paths in a service deployment.

The control socket uses mode 0600. It is stored under dataDir when the path fits the operating system's Unix socket limit, otherwise it uses the current operating-system user's private cache directory. Run these commands as the same user as the service:

    tgbot --config "$HOME/.local/share/tgbot/bots.json" --control list
    tgbot --config "$HOME/.local/share/tgbot/bots.json" --control status
    tgbot --config "$HOME/.local/share/tgbot/bots.json" --control stop --bot project-dev
    tgbot --config "$HOME/.local/share/tgbot/bots.json" --control restart --bot project-dev
    tgbot --config "$HOME/.local/share/tgbot/bots.json" --control reload

## Telegram MCP server

Run tgbot mcp-server --config /path/to/bots.json as the operating-system account that owns the encrypted Tgbot Telegram login. The command starts an independent stdio MCP server. It calls Telegram's user API directly and does not connect to the running Tgbot service or its Unix control socket.

The MCP server exposes list_bots, send_message, and get_chat_history. list_bots reads the Bots managed by the logged-in Telegram account. send_message accepts a Bot ID or username, sends a text message directly to that Bot, and returns immediately with the sent_message_id. get_chat_history reads incoming and outgoing messages from the selected Bot chat. It returns the newest 20 messages by default, accepts a limit from 1 to 100, and supports paging toward older messages with before_message_id set to the previous page's next_before_message_id.

Configure an MCP client to launch the command. Set HOME and, when used by the Tgbot profile, XDG_CONFIG_HOME and TGBOT_PROFILE_DIR to the same values used by the account holding the Tgbot credentials. This lets the MCP process open the same encrypted account session and master key.

    {
      "mcpServers": {
        "tgbot-telegram": {
          "command": "/home/hatch/.local/bin/tgbot",
          "args": [
            "mcp-server",
            "--config",
            "/home/hatch/workspace/tgbot/bots.json"
          ],
          "env": {
            "HOME": "/home/hatch"
          }
        }
      }
    }

The Telegram user account must have a prior conversation with each Bot before it can send that Bot a message. Telegram does not permit a user account to start a Bot conversation through the API. Bot replies appear in get_chat_history after the Bot sends them.

Add and sign in to independent Antigravity accounts with the agy CLI installed for the service account:

    tgbot agy --config "$HOME/.local/share/tgbot/bots.json" add work
    tgbot agy --config "$HOME/.local/share/tgbot/bots.json" list
    tgbot agy --config "$HOME/.local/share/tgbot/bots.json" login work
    tgbot agy --config "$HOME/.local/share/tgbot/bots.json" remove work

The add command starts Google's official agy login --no-browser flow. Tgbot passes a separate GEMINI_HOME for the named account and leaves Google's credential files under that private account directory. Complete sign-in in the terminal, then choose agy · work in that Bot's Telegram Provider menu. Named accounts are shared by the Tgbot installation, while each Bot stores its own selected account, model, and ACP session. Use CLI default to use the account already configured for agy in the service environment.

## Separate production and test instances on macOS

Install the production and test instances under separate directories in `~/Library/Application Support/Tgbot`. Each instance has its own binary, `bots.json`, `dataDir`, credential vault, bot workspaces, logs, CLI wrapper, and LaunchAgent. The test instance also runs with a dedicated `HOME`, which gives it a separate Tgbot master key, macOS user cache, and CLI configuration for providers other than Codex and Pi. Codex and Pi are configured to use the existing local `~/.codex` and `~/.pi/agent` logins. CodeBuddy uses `test-home/.codebuddy` in the test instance and needs a separate login there. Keep the test and production Telegram Bot usernames and workspaces distinct.

The production instance uses the normal macOS account and its existing provider CLI logins. The test instance uses `~/Library/Application Support/Tgbot/test-home` for its isolated Tgbot environment, while Codex and Pi use the existing local `~/.codex` and `~/.pi/agent` logins. This lets a test Bot use the local Codex and Pi CLIs without another OAuth login. CodeBuddy uses the isolated `test-home/.codebuddy` configuration and credentials. The test instance still requires its own Telegram account login and Manager Bot setup. A test Bot created or deleted under the test profile does not change the production registry.

Build and install both binaries from the repository root. The macOS installer builds the CGO-free Darwin binary, creates the isolated profile directories, installs the CLI wrapper and LaunchAgent, and reloads that profile's service. It configures the `test` profile's embedded WebApp server on `127.0.0.1:8766` so it does not conflict with `production` on the default `127.0.0.1:8765`:

    TGBOT_GO=/opt/homebrew/bin/go python3 scripts/install-macos.py production
    TGBOT_GO=/opt/homebrew/bin/go python3 scripts/install-macos.py test

Use absolute paths in each instance's `bots.json` and keep the data directories separate:

    production dataDir: ~/Library/Application Support/Tgbot/production/data
    test dataDir:       ~/Library/Application Support/Tgbot/test/data

The CLI wrappers are `~/bin/tgbot-production` and `~/bin/tgbot-test`. The test wrapper sets its isolated `HOME` before running the test binary and points Codex and Pi at the existing local provider directories. Other provider CLI configuration directories, including CodeBuddy at `test-home/.codebuddy`, remain isolated under the test HOME.

Authenticate CodeBuddy for the test instance separately with the same isolated config directory used by its LaunchAgent:

    CODEBUDDY_CONFIG_DIR="$HOME/Library/Application Support/Tgbot/test-home/.codebuddy" codebuddy

Then enter `/login` in CodeBuddy's CLI. Manage the Tgbot profiles with these commands.

    tgbot-production list
    tgbot-test list
    tgbot-test login --app-file "/path/to/Telegram API.md"
    tgbot-test manager
    tgbot-test create --bot my_test_assistant --name "Test assistant" --username my_test_assistant_bot --provider codex
    tgbot-test show --bot my_test_assistant
    tgbot-test update --bot my_test_assistant --manager
    tgbot-test update --bot my_test_assistant --no-manager

The test profile's Telegram account must be logged in before updating a project Bot. Replace `tgbot-test` with `tgbot-production` to manage the production profile. `tgbot-test manager` saves the test profile's BotFather Management Mode credential for creating project Bots and refreshing their tokens. `--manager` enables the Agent Manager tools for one registered project Bot.

The macOS profile wrappers inject their own configuration path, so add Antigravity accounts without a --config option:

    tgbot-production agy add work
    tgbot-test agy add test-google
    tgbot-production agy list

Each profile keeps its Antigravity sign-ins in its own Tgbot data directory. After signing in through the terminal prompt, select the named account from the Bot's Provider menu in the matching profile.

Separate LaunchAgent definitions are installed at `~/Library/LaunchAgents/com.tgbot.production.plist` and `com.tgbot.test.plist`. Both services can run with zero configured Bots because they start with `--allow-empty`, so the CLI can create the first Bot and reload the running instance automatically. Start either instance manually with `launchctl bootstrap gui/$(id -u) <plist-path>` and stop it with `launchctl bootout gui/$(id -u)/<label>`. Use `launchctl kickstart -k gui/$(id -u)/<label>` to restart it. The labels are `com.tgbot.production` and `com.tgbot.test`.

The macOS installer should preserve the current Telegram account session and Manager Bot credential only in the production vault. Never copy the production `dataDir`, Tgbot credential files, or master key into the test profile. Set up the test Telegram account session and Manager Bot independently. Codex and Pi are the exceptions for provider CLI configuration because the test wrapper explicitly uses the existing local logins.

Configuration reload adds and removes bots and restarts profiles whose settings changed. Provider/model default changes clear persisted selection overrides and native provider sessions. Workspace changes clear native provider sessions. Changing dataDir requires restarting the service.

For a consistent backup, stop Tgbot and copy the configured data directory, including each conversation.sqlite, MEMORY.md, uploads, and provider session directory. Restore by stopping the service, restoring the same directory structure and ownership, then starting Tgbot. SQLite migrations run at startup and preserve the existing database.

## Delivery semantics and limits

Inbound updates are idempotent by Telegram update ID. Queued jobs remain persisted and resume in order after restart. Completed answers and file paths are persisted before sending and retried from an outbox after restart. Telegram does not provide an idempotency key for sendRichMessage or sendDocument, so a crash after Telegram accepts a reply or attachment but before Tgbot records delivery can result in duplicate delivery. Running provider work is marked interrupted after restart and is not replayed automatically because it may already have modified project files.

Live Telegram tests requiring a test token and deployment workspace must be run in the deployment environment. A local Bot API-compatible test covers private Owner handling, group rejection, Update deduplication, queued execution, and reply delivery. Optional authenticated adapter smoke tests can be run with TGBOT_LIVE_CLAUDE_TEST=1, TGBOT_LIVE_CODEBUDDY_TEST=1, TGBOT_LIVE_CODEX_TEST=1, TGBOT_LIVE_PI_TEST=1, or TGBOT_LIVE_ANTIGRAVITY_TEST=1. The CodeBuddy test checks a real CLI tool call and native session resume. Pi uses OpenRouter's free recursive/flint-v1.1 model. TGBOT_LIVE_PROVIDER_SWITCH_TEST=1 runs the full live Codex → Pi → Antigravity → Codex context-handoff chain. Local unit tests also cover persistence, context compaction, configuration, Codex/Claude/CodeBuddy/Pi event parsing, Claude and Codex-compatible session fallback, Pi cancellation, ACP resume rejection fallback, and the control socket.

Run the authenticated adapter smoke tests individually with:

    TGBOT_LIVE_CODEX_TEST=1 go test ./internal/provider/codex -run '^TestLiveAuthenticatedTurn$' -count=1
    TGBOT_LIVE_CODEBUDDY_TEST=1 go test ./internal/provider/codebuddy -run '^TestLiveAuthenticatedTurn$' -count=1
    TGBOT_LIVE_PI_TEST=1 go test ./internal/provider/pi -run '^TestLiveAuthenticatedTurn$' -count=1
    TGBOT_LIVE_ANTIGRAVITY_TEST=1 go test ./internal/provider/antigravity -run '^TestLiveAuthenticatedTurn$' -count=1
    TGBOT_LIVE_PROVIDER_SWITCH_TEST=1 go test ./internal/bot -run '^TestLiveProviderSwitchRetainsApplicationTranscript$' -count=1
