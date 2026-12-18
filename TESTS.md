<h1 align="center">Release verification</h1>

<p align="center">
  <a href="README.md">Log Manager</a> &nbsp;·&nbsp;
  <strong>English</strong> &nbsp;·&nbsp; <a href="docs/releaseVerificationUk.md" lang="uk">Українська</a>
</p>

Run the suite from the project root. [The overlay](tests/overlay.json) gives the files in [tests/testdata](tests/testdata/) virtual `_test.go` names inside their original packages. This keeps private functions accessible to tests. Plain `go test ./...` skips these files.

```sh
go test -overlay tests/overlay.json ./...
```

## Local checks

Tests ran on Windows amd64 with Go 1.27.5. Local HTTP and WebSocket servers simulate Discord with synthetic credentials.

| Check | Result |
| --- | --- |
| `go mod tidy -diff`, `go mod verify` | No module changes. Checksums verified. |
| `gofmt -l cmd internal tests`, `go vet -overlay tests/overlay.json ./...` | No findings |
| `go test -overlay tests/overlay.json -count=1 -cover ./...` | Passed. Statement coverage in `internal/bot` was about 78%. |
| `go test -overlay tests/overlay.json -race -shuffle=on -count=3 ./...` | Passed with Clang 20 targeting MinGW |
| Windows and Linux amd64 builds | Both compiled. The Linux build has CGO disabled. |

The earlier release audit also checked that an invalid metadata key stops the Windows binary before it connects to Discord. The initial scan on Go 1.26.3 found 21 reachable standard library vulnerabilities. The scan with `govulncheck` v1.11.0 on Go 1.27.5 found none.

<details>
<summary>Run the checks locally</summary>

The race detector requires CGO and a compatible C compiler.

```sh
go mod tidy -diff
go mod verify
gofmt -l cmd internal tests
go vet -overlay tests/overlay.json ./...
go test -overlay tests/overlay.json -count=1 -cover ./...
go test -overlay tests/overlay.json -race -shuffle=on -count=3 ./...
```

The tests cover Gateway startup and shutdown, command permissions, modal submissions, panel layout, ownership, viewer changes, topic validation, panel recovery, webhook rotation, rollback and member departures. They also check lock release, reservation limits, duplicate events and expired rate-limit buckets.

</details>

## Discord requests

[`TestRequestCounts`](tests/testdata/releaseChecks.go) checks REST calls per operation. The counts exclude the interaction acknowledgement and final reply. The fixture tracks whether the panel is pinned.

| Scenario | Original Go client | Current Go client |
| --- | ---: | ---: |
| Repeat setup with the same channel, category and pinned panel | 18 | 5 |
| Grant access to two viewers at once | 21 | 9 |
| Check an unchanged channel with two viewers | 8 | 5 |

Setup now reuses role and member data within each operation. When updating several viewers, the bot reuses the verified channel response for the next change. Unchanged panels need no edit or webhook lookup.

<details>
<summary>Rate limits and comparison with Python</summary>

The old client used 64 hash values per method and resource type. Different routes could overwrite each other's limits, and routes sharing a Discord bucket could run independently.

The current transport tracks [Discord buckets and major resources](https://docs.discord.com/developers/topics/rate-limits), spaces authenticated requests and shares cooldowns across concurrent callers. Interaction endpoints have separate limits. The client retries at most three times and respects the request deadline.

The [discord.py HTTP client](https://github.com/Rapptz/discord.py/blob/master/discord/http.py) also associates route hashes with major parameters. We had no equivalent Python bot or production traffic trace for a direct comparison. The local request counts cannot predict how often Discord will return HTTP 429.

</details>

## Live-server checklist

Use a disposable server and test accounts. Live load testing and long-running memory profiling are still pending.

- [ ] Confirm that a member can run `/ping` but cannot run `/setup`. Run setup twice as an administrator who does not own the server. Check that only one panel exists.
- [ ] Create a channel as a regular member. Check the pinned settings panel, webhook warning and separate viewer and deletion controls. Confirm that another member cannot see the channel.
- [ ] Add that member as a viewer. Check that they can read logs but cannot post or retrieve the webhook. Remove them and verify access again.
- [ ] Send a test message, regenerate the webhook and verify that the old URL stops working. Keep both URLs out of screenshots and logs.
- [ ] Unpin the panel and run `/log panel`. Delete only the panel message and run the command again. Check that other pins remain intact.
- [ ] Restart with the same metadata key. Check the panels, cancel a deletion and then confirm it on a disposable channel. Test owner departure with a separate channel.
- [ ] Monitor memory use and rate-limit warnings under typical load. Verify that the supervisor stops and restarts the bot cleanly.
