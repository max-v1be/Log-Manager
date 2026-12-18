<h1 align="center">Hosting Log Manager</h1>

<p align="center"><a href="../README.md">Log Manager</a> &nbsp; · &nbsp; <strong>English</strong> / <a href="hostingUk.md">Українська</a></p>

## Installation

Log Manager runs as a single process. **It uses no database and needs no additional services.** The host needs CA certificates and outbound HTTPS and WebSocket access to Discord. No inbound port is required.

### 1. Install the bot on Discord

1. Create a dedicated application in the [Discord Developer Portal](https://discord.com/developers/applications). At startup, the bot replaces the application's global commands.
2. Under **Bot**, generate a token and enable **Server Members Intent** so the bot can detect when members leave.
3. Configure **Guild Install** with the `bot` and `applications.commands` scopes. Grant the permissions below and install the bot on your server.

<details>
<summary>Bot permissions · <code>8515703330536529</code></summary>

The bot can run without `Administrator`. Discord [limits which permissions a bot can allow or deny](https://docs.discord.com/developers/resources/guild#create-guild-channel) when creating channels. Check the bot's permissions in the panel channel and the target category as well.

| Purpose | Discord permissions |
| --- | --- |
| Channels and panels | Manage Channels, Manage Roles, Manage Webhooks, View Channels, Read Message History, Send Messages, Embed Links, Pin Messages, Use Application Commands |
| Read-only access | Create Instant Invite, Add Reactions, Send TTS Messages, Manage Messages, Mention Everyone, Use External Emojis, Use External Stickers, Use Activities, Send Voice Messages, Send Polls, Use External Apps, Bypass Slowmode |
| Thread restrictions | Manage Threads, Create Public Threads, Create Private Threads, Send Messages in Threads |

</details>

### 2. Configure the bot

Use Go 1.27.5 (minimum 1.26.12). Run these commands from the project root. Skip the [`.env.example`](../.env.example) copy if `.env` exists.

```sh
go mod download
cp -n .env.example .env
```

The bot reads `.env` from its working directory. Process environment variables take precedence.

| Variable | Value |
| --- | --- |
| `DISCORD_TOKEN` | Required. Bot token without the `Bot ` prefix |
| `LOG_METADATA_KEY` | Required. 32 random bytes as 64 hexadecimal characters or standard Base64 |
| `LOG_LEVEL` | Optional. `debug`, `info` (default), `warn` or `error` |

For a **new installation**, generate the key once with `openssl rand -hex 32`. Save it in a secret manager. Reuse it across upgrades and token changes. Without the original key, the bot cannot verify existing channels.

### 3. Start the bot

```sh
go run ./cmd/bot
```

Run `/ping` in Discord to check the connection, then [create your first channel](../README.md#first-channel).

## Deployment

The compiled binary runs without Go. Run **one instance per Discord application** under an unprivileged account. Locks, cooldowns and request queues are local to the process.

### Linux amd64

Build with a POSIX shell on your development machine or CI runner.

```sh
sh scripts/buildLinux.sh
```

Copy `dist/logManager` to the host. Set the environment variables in your service manager or hosting panel. Start the bot from its deployment directory.

```sh
chmod +x logManager
./logManager
```

Configure automatic restarts on failure. Before replacing the binary, stop the process with `SIGTERM`.

### Pterodactyl

Use a Linux amd64 container with CA certificates. Upload the [Linux build](../scripts/buildLinux.sh) output, `dist/logManager`, and run `chmod +x logManager` on the host. Set the environment variables above. The allocated port can stay unused.

| Setting | Value |
| --- | --- |
| Startup Command | `./logManager` |
| Stop Command (Egg) | `stop` |

Click **Stop** or type `stop` in the server console. The bot also handles `SIGINT` and `SIGTERM`. It cancels pending work and closes the Discord connection. If shutdown stalls, the process exits after five seconds.

If typing `stop` works but the button does not, ask the host to check the Egg's [Stop Command](https://docs.pterodactyl.io/v2/guides/egg-creation/egg-config-parser#stop-command). If neither works, check that the startup script forwards standard input or signals to the bot.

### Native build for the current machine

```sh
go build -trimpath -o logManager ./cmd/bot
./logManager
```

On Windows, use PowerShell.

```powershell
go build -trimpath -o logManager.exe ./cmd/bot
.\logManager.exe
```

<a name="recovery"></a>
## Channel recovery

Each managed channel has an encrypted line in its topic. It records server and channel IDs, the panel message ID, setup progress and the owner or category IDs. The bot protects this data with AES-256-GCM and a per-server key.

Keep the `logbot:2;` line in place. Never copy it to another channel. The bot also reads `logbot:v2;` and `logbot:V2;` and updates the prefix the next time it writes metadata.

When a server becomes available, the bot checks memberships and restores missing panels. Use `/log panel` to pin a panel again or **Regenerate webhook** to replace a missing webhook. If verification fails or setup was interrupted, check the key, topic and permissions before deleting anything.

<details>
<summary>Panel location and category limits</summary>

By default, `/setup` uses the current text channel. On first setup, the bot creates a **Logs** category unless you choose one. Running the command again in the same channel reuses the panel. Choosing another channel moves the panel.

Changing the category only affects new channels. When a category reaches 50 channels, the bot uses another configured category or creates one.

</details>

## Development

[DiscordGo](https://github.com/bwmarrin/discordgo) handles Gateway v10 events. The bot uses Go's `net/http` for Discord REST API v10 and [godotenv](https://github.com/joho/godotenv) for local configuration. See [`go.mod`](../go.mod) for pinned versions.

### Project structure

| Path | Responsibility |
| --- | --- |
| [`cmd/bot/`](../cmd/bot/) | Configuration, logging and shutdown |
| [`internal/bot/`](../internal/bot/) | Commands, panels, permissions, webhooks, rate limits and recovery |
| [`internal/assets/`](../internal/assets/) | Embedded webhook avatar |
| [`tests/`](../tests/) | Test suites and Go overlay |
| [`scripts/buildLinux.sh`](../scripts/buildLinux.sh) | Linux amd64 build with CGO disabled |

[Release verification](../TESTS.md) covers local tests, Discord request counts and checks to run on a test server.
