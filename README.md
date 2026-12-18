<a name="top"></a>
<p align="center"><strong>English</strong> &nbsp; / &nbsp; <a href="README.ua.md" lang="uk">Українська</a></p>

<p align="center">
  <img src="docs/images/logManager.svg" width="100%" alt="Log Manager">
</p>

<p align="center">
  <strong>Send application logs to private Discord channels.</strong><br>
  Each channel has its own webhook. You choose who can read the logs.
</p>

<p align="center">
  <a href="docs/hosting.md"><strong>Install the bot</strong></a> &nbsp; · &nbsp;
  <a href="#commands">Commands</a> &nbsp; · &nbsp;
  <a href="docs/hosting.md#pterodactyl">Pterodactyl</a> &nbsp; · &nbsp;
  <a href="TESTS.md">Tests</a>
</p>

<a name="first-channel"></a>
<table>
  <tr>
    <td width="50%" align="center" valign="top">
      <p><strong>Create a channel</strong></p>
      <p><img src="docs/images/logChannels.png" width="410" alt="Log channels panel in Discord"></p>
      <p>An administrator runs <code>/setup</code> once.<br>
      Select <kbd>Create channel</kbd> and enter a name.</p>
      <p><code>API Errors</code> &nbsp; → &nbsp; <code>#api-errors</code></p>
    </td>
    <td width="50%" align="center" valign="top">
      <p><strong>Connect your app</strong></p>
      <img src="docs/images/channelSettings.png" width="410" alt="Pinned webhook and viewer controls">
    </td>
  </tr>
</table>

Open the pinned panel and select <kbd>Show webhook</kbd>. Only you see the reply. Copy the URL into your app and send a test message. It should appear in `#api-errors`.

> [!IMPORTANT]
> Anyone with the webhook URL can post to the channel. If the URL leaks, select <kbd>Regenerate webhook</kbd>, confirm and update your app. This disables the old URL and keeps existing messages.

## Commands

| Command | Who can use it | What it does |
| --- | --- | --- |
| `/ping` | Any server member | Checks response time |
| `/setup [channel] [category]` | Anyone with `Administrator` | Publishes or updates the creation panel |
| `/log panel` | Channel owner | Restores and pins the settings panel |
| `/log webhook` | Channel owner | Shows the webhook URL privately |
| `/log members` | Channel owner | Lists up to 25 viewers per page |

Commands work in servers only. Run `/log` commands inside your own log channel. Server administrators can see private channels, but the bot reserves owner controls for the person who created the channel. Server settings can further restrict command use.

Under **Viewers**, use <kbd>Add</kbd> or <kbd>Remove</kbd> to manage read access. Select <kbd>View list</kbd> to see the current viewers. The owner can pin messages.

## Hosting

Run one Go binary with outbound access to Discord. **No database, extra services or inbound port are required.**

See the [hosting guide](docs/hosting.md) for Discord permissions, configuration, builds and deployment.

### Resource Usage

| Resource | Approximate usage |
| --- | --- |
| Runtime RAM | Up to 8 MB on average |
| Build RAM | 148 MB max |
| Disk space | ~130 MB |

These figures come from one server. **Compilation needs substantially more RAM than normal operation.** Build elsewhere if the host has a low memory limit. Usage varies with the environment, Go toolchain, build cache and workload.

## Storage and recovery

Discord stores messages, webhooks and channel permissions. The bot fetches webhook URLs on demand. Keep tokens, keys and webhook URLs out of logs and source control.

> [!WARNING]
> Confirming <kbd>Delete channel</kbd> permanently removes the channel, messages and webhooks. The bot also deletes a channel when it confirms that its owner has left the server. There is no local backup.

[Channel recovery](docs/hosting.md#recovery) · [Project structure](docs/hosting.md#development) · [Release checks](TESTS.md)

---

<p align="center">
  <a href="#top">Back to top</a> &nbsp;·&nbsp;
  <a href="README.ua.md">Українська</a> &nbsp;·&nbsp;
  <a href="https://icons8.com/">Icons8</a> <a href="https://img.icons8.com/fluency-systems-filled/100/e0474c/log.png">Log icon</a> (<a href="https://icons8.com/license">license</a>)
</p>
