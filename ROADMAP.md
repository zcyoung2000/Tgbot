# Tgbot roadmap

## Product boundary

One Telegram Bot Token maps to one project Bot, one private owner conversation, one workspace, one persistent queue, and one active provider turn at a time. Configured bots are independent and may run concurrently. Group chat, Telegram Topics, multi-thread sessions, Bot-to-Bot communication, and approval UI are out of scope.

Status markers use [x] for implemented and locally verified, [~] for partial or missing an environment-dependent verification, and [ ] for work still open.

## Phase 0 — Tgbot foundation

- [x] Name the service and executable Tgbot / tgbot.
- [x] Load project Bots from the encrypted creation registry for the configured data directory.
- [x] Restrict each bot to its configured owner and private chat.
- [x] Give each bot a workspace, data directory, SQLite database, memory file, provider session, and FIFO lane.
- [x] Persist user and assistant messages in SQLite.
- [x] Include Bot Soul and editable MEMORY.md in provider instructions.
- [x] Build with CGO disabled.

## Phase 1 — Reliable single-bot operation

- [x] Persist inbound update IDs and job records transactionally. Telegram retries do not enqueue duplicate turns.
- [x] Track queued, running, completed, failed, cancelled, and interrupted task states.
- [x] Recover queued tasks at startup and mark in-flight tasks interrupted without replaying them. Remove stale progress messages and notify the owner.
- [x] Persist completed answers before Telegram delivery and retry pending deliveries after restart.
- [x] Cancel provider work on process shutdown and leave it recoverable as interrupted. /stop cancels an owner-requested turn and records it as cancelled.
- [x] Send an initial working indicator, refresh long-running Telegram progress every 15 seconds, and split replies at Unicode scalar boundaries within Telegram's UTF-16 limit.
- [x] Return clear errors for unsupported audio/video, file-size rejection, provider startup, provider turn, and Telegram delivery failures.
- [x] Exercise owner-only private-message handling, Update deduplication, FIFO job execution, and Telegram reply delivery through a local Bot API-compatible test server.
- [x] Bound the provider prompt and deterministically retain recent messages with a durable extractive summary of older messages.
- [~] Run a real private-chat test with a test token and a disposable workspace. The local Bot API integration test passes. A private test-token request timed out before a token was provided.

**Exit status** Local crash, deduplication, persistence, and context tests pass. Live Telegram delivery and interrupted-turn behavior still need a deployed smoke test.

## Phase 2 — Multiple bot lifecycle and configuration

- [x] Start bot runtimes independently so one bot's missing token, CLI, or invalid local setup does not block healthy bot runtimes.
- [x] Reject duplicate configured IDs, duplicate Telegram tokens/identities, unsupported providers, and shared data paths.
- [x] Add an example with separate developer and research bots.
- [x] Check workspace read/write access and provider executable presence at startup.
- [x] Check provider authentication. Codex, Claude Code, and Antigravity login status run at startup and provider switch. Pi checks readiness when a model is configured. On this host, Codex, Claude Code login status, Antigravity login status, and Pi's configured OpenRouter free model are available. The Anthropic API returned HTTP 503 during the latest Claude live-turn check.
- [x] Add an administrative CLI/control socket to list, inspect, stop, and restart individual running bots.
- [x] Reload bot configuration while running. Provider/model default changes clear saved overrides and sessions. Workspace changes clear sessions. Changing dataDir requires a full process restart.

**Exit status** Several bots can run concurrently with isolated runtime state, and the local control socket can manage their lifecycle.

## Phase 3 — Provider adapters and switching

- [x] Implement Codex CLI, Claude Code CLI, CodeBuddy CLI, Pi RPC, and Antigravity ACP adapters behind one Provider interface. CodeBuddy uses stream-json, native session resume, Bot-private `.codebuddy/skills` links, and per-turn usage snapshots.
- [x] Use the ACP Go SDK for Antigravity protocol messages.
- [x] Normalize generated text and tool activity into common provider events.
- [x] Persist provider-native cursors per bot and provider.
- [x] Add /provider and /model commands. Provider CLI presence is checked before switching.
- [x] Start a provider-native session on switch and seed it with bounded application transcript and summary when the adapter supports it.
- [x] Test Codex and Claude expired-session fallback, ACP resume rejection fallback, Pi handled responses/cancellation, and token usage with fake CLIs.
- [x] Run authenticated turns against Codex, Pi, and Antigravity. A live Codex → Pi (OpenRouter free model) → Antigravity → Codex chain retained a randomly chosen codeword through application-level transcript handoff.
- [x] Verify live provider turn processes exit after completion. Cancellation and non-zero process exits are additionally covered by fake CLI tests.

**Exit status** Codex, Pi, Antigravity, and CodeBuddy each passed a real authenticated turn. CodeBuddy also passed a real CLI tool-call and native-resume test. The live cross-provider context handoff passed across Codex, Pi, and Antigravity. Claude Code CLI parsing, session fallback, and authentication checks pass locally. A real Claude turn remains environment-dependent because the upstream API returned HTTP 503.

## Phase 4 — Files and long-running context

- [x] Receive Telegram documents and photos, enforce a 20 MiB bound, and store them under the bot data directory.
- [x] Pass stable local file paths to the Provider.
- [x] Let the owner return regular workspace files with /send, with path traversal and Telegram size checks.
- [x] Compact older transcript entries into a bounded durable extractive summary while keeping recent turns verbatim.
- [x] Bound retrieved MEMORY.md and support explicit memory updates with /memory add.
- [x] Add /clear and /reset with documented transcript, summary, provider-session, memory, and project-file behavior. Both cancel active and queued work before clearing.
- [x] Log per-turn duration, provider, model, and reported usage. Persist provider-reported token counts and cost in the job record. ACP cost is reported as cumulative session cost when the agent supplies it.
- [x] Automatically attach provider-created files when the final answer includes a TGBOT_FILE: workspace-relative/path line. Attachments are persisted in the delivery outbox.

**Exit status** Text, document, and photo inputs, bounded conversation state, marker-based generated-file attachments, and available provider usage reporting are implemented.

## Phase 5 — Installation and operations

- [x] Add reproducible CGO-free build jobs for Linux amd64/arm64 and macOS amd64/arm64.
- [x] Run tests, vet, module verification, and shell syntax checks for pull requests and main-branch pushes.
- [x] Add a systemd service example.
- [x] Use structured logs with bot and job identifiers. Keep Bot tokens in the encrypted credential vault and out of logs.
- [x] Add status output, executable startup checks, data permissions, backup/restore, token rotation, and migration guidance.
- [~] Measure binary size, idle memory, startup time, and first-response latency on the target cloud host. Local stripped builds are 11–12 MiB across the four targets. Idle memory, startup, and first-response measurements need the target host.
- [~] Publish tagged release assets. The workflow now publishes all four binaries on tgbot-v* tags using GITHUB_TOKEN. The checkout has no Git remote, so a tagged release could not be triggered here.
- [ ] Replace the temporary Go module path tgbot with the repository module path after a Git remote is established.
- [x] Add Linux systemd install and update commands with prior-binary rollback on failed restart.

**Exit status** Local build and service deployment materials exist. Cloud measurements, public releases, and repository-specific installation remain open.

## Deferred product scope

- Group chat, Telegram Forum Topics, and Bot-to-Bot communication.
- Human approval UI or per-tool approval policies.
- Multiple owners or separate conversations per Telegram user.
- Multi-user task board and external public administration.

## Phase 6 — In-product Telegram account and Bot lifecycle

- [x] Add a Go MTProto account-session foundation using github.com/gotd/td.
- [x] Add Managed Bot creation through bots.checkUsername and bots.createBot.
- [x] Add Manager Bot token retrieval through the official getManagedBotToken Bot API method.
- [x] Add an interactive QR/phone account-login command that collects login data locally without logging it.
- [x] Add an encrypted private credential store for Telegram account sessions and Manager Bot Tokens.
- [x] Validate an explicitly supplied Manager credential with Bot Management Mode already enabled.
- [x] Register confirmed creation IDs before fetching tokens. Limit the Supervisor, owned/list, and all mutations to the current instance’s creation registry.
- [x] Add CLI CRUD operations for creating, listing, viewing, updating local runtime settings and Telegram profile info, and refreshing project Bot tokens.
- [x] Remove a project registration and stop its runtime while preserving workspace data. Support permanent Telegram deletion through a username-confirmed BotFather flow, then verify the account bot list before clearing local registration.
- [~] Account login and Manager Bot setup passed live Telegram checks. Real Managed Bot creation remains unverified until explicitly requested with a Bot name and username.

## Phase 7 — Reliability, inline controls, voice STT, schedules, and CLI upgrades

- [x] Migrate file locking to a shared `internal/filelock` wrapper over `github.com/gofrs/flock` (including Skill store write locking and short-lived read locks for `tgbot mcp-server` and read-only CLI commands).
- [x] Replace `gopkg.in/yaml.v2` with `go.yaml.in/yaml/v3`, hand-rolled Markdown code-range scanning with `github.com/yuin/goldmark`, hand-rolled rate limiting with `golang.org/x/time/rate`, and CLI parsing with `github.com/spf13/cobra`.
- [x] Fix Codex `app-server` EOF hang, tool event emission, empty resume model, and process-group cleanup; fix Claude/CodeBuddy `scanLoop` break, stdout drain, and resume error name; fix Pi `Steer` timeout and stdout drain; fix Antigravity `StdoutPipe` shutdown ordering and cross-provider cursor clearing on switch; fix BotFather pagination stale-page race; fix `finalWaiting` leak on non-429 delivery failures; prevent failed/cancelled turns from polluting conversation history.
- [x] Upgrade Bot controls to stateless Telegram Inline Keyboards + CallbackQuery with an inline Stop button on progress messages.
- [x] Add `/queue` (view/cancel queued jobs), `/usage` (token & cost summaries), enhanced `/status`, configurable per-turn timeout (`--turn-timeout`), and Bot default timezone (`--timezone`).
- [x] Add pluggable Voice/Audio transcription (`internal/transcribe`: `openai`, `whisper-cli`, `mlx_whisper`).
- [x] Implement persistent scheduled reminders and agent turns (`PRAGMA user_version = 2`, `scheduled_tasks`, `scheduled_runs`, DST-aware calendar rules, misfire `run_once`/`skip`, `/schedule` commands, `tgbot-manager schedule`, and `wake-schedule` control command).
- [x] Separate binary self-update into `tgbot self-update`, add `tgbot agy remove`, local `tgbot mcp list|add|delete`, and `tgbot doctor`.
- [x] Add embedded Telegram Mini App dashboard enabled by default on `127.0.0.1:8765` (`internal/webapp`, `internal/doctor`, `store.DailyUsage`, `bot.LiveEvent` SSE, `/panel` and `MenuButtonWebApp`, zero-emoji mobile-first UI).

## Phase 8 — OpenMausBot-inspired reliability & productivity upgrades

- [x] Provider fixes & parity: Pi `rpc_chunk` 64 MiB frame reassembly, fallback `mcp.json` wiring, `--no-session` ephemeral mode, and base64 image input; Antigravity ACP `ResumeSession` MCP sync, `>= 1.5.0` prompt steering, and `ImageBlock` multimodal input; Claude synthetic `authentication_failed` / `usage_limit_reached` refusal classification & base64 image blocks; Codex structured auth/busy-writer/usage-limit classification with reset timestamp parsing, model-vs-engine scope, busy-thread resume fallback, and `localImage` input.
- [x] SQLite schema v3 (`PRAGMA user_version = 3`): O(1) interval catch-up math, 12h catch-up window (`missed`), 15s catch-up stagger, 3-failure exponential backoff (1h -> 4h) with single owner alert, shell `precheck_cmd` (0-token filtering), `silent_if_empty` (`[SILENT]` / `NOTHING_NEW`), `isolated_session` (default true), `remember_last_run`, per-task `model` override, `Run Now`, and per-bot `tgbot-schedule` tool.
- [x] Loop Guard consecutive identical failure protection (`steerAt=5`, `unattendedStopAt=20`, configurable via `bots.json` / `TGBOT_LOOP_GUARD`).
- [x] MCP stdio health probing, fingerprint cache (`dataDir/mcp-health.json`), consecutive-timeout auto-isolation (3 timeouts / 30m failed TTL / 6h healthy TTL), and Mini App live Test button.
- [x] Usage Caps (daily/monthly USD & token limits, 80% warning once, 100% enforcement for `unattended` or `all`).
- [x] Skills per-bot enable/disable toggles (`disabled-skills.json`), 100-skill / 32 KB prompt index budget, and non-blocking risk scanning (`pipe-to-shell`, `large-base64`, `invisible-unicode`).
- [x] Soul & `MEMORY.md` revision history (last 30 per kind) with one-click revert, System Prompt preview with byte breakdown, optional Auto Memory Capture (default off) with inline Undo button, optional outbound TTS voice notes (`internal/tts`: `openai`, `fish`, `macos`, `/voice`), SQLite FTS5 trigram message search, and HMAC/Bearer-authenticated external Webhooks (`/api/webhooks/{botId}/{webhookId}`).
