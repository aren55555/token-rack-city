<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/logo-night.svg">
    <img src="docs/brand/logo-day.svg" alt="token-rack-city" width="560">
  </picture>
</h1>

**Self-hosted token-usage leaderboards for AI coding tools.**

Run a tiny background daemon (`trc`) on your machines. It watches your local
Claude Code and Codex usage and reports **only token counts** to the
leaderboards you've joined: one for work colleagues, another for friends, as
many as you like. Each leaderboard (`trc-server`) is its own private group,
hosted by whoever runs it, with a web UI for comparing usage by model, by tool,
and over time.

> **Status:** early development. You can run a board, join it, and see it
> in the web UI (`trc open`), and `trc` reports your usage in the background
> from login. Packages are set up but not yet released. See
> [docs/DESIGN.md](docs/DESIGN.md) for the full design and open questions.

## How it works

```
 your laptop                              leaderboard instances
┌──────────────────────────────┐         ┌─────────────────────────────┐
│ Claude Code ─┐               │  gRPC   │ trc-server (work)           │
│ Codex ───────┼─▶ trc daemon ─┼────────▶│  web UI · storage · invites │
│ (local logs) ┘   signs every │         └─────────────────────────────┘
│                  push with   │  gRPC   ┌─────────────────────────────┐
│                  your key    ├────────▶│ trc-server (friends)        │
└──────────────────────────────┘         └─────────────────────────────┘
```

- **`trc`**: a headless daemon and CLI for macOS, Linux and Windows. It sleeps
  until your tools write new usage, then sends hourly token counts to every
  leaderboard you've explicitly joined. It depends only on the Go standard
  library, Google's Go modules (gRPC, protobuf, `golang.org/x`), and a zstd
  decoder for compressed Codex logs.
- **`trc-server`**: a single-binary leaderboard with automatic TLS, embedded
  storage that stays within a disk budget, and a server-rendered web UI.
- **Identity** is a key pair you own. Every call is signed with it, and key
  rotation keeps your identity stable. There is no recovery, so back it up:
  `trc key export` writes a passphrase-protected file, and `trc key import`
  also accepts an Ed25519 key from a password manager
  (`op read "op://Private/trc/private key" | trc key import`).

## Joining a leaderboard

The owner clicks **Invite** and sends you a link. Open it: it shows how to
install `trc` on your OS and the one command that joins:

```console
brew install --cask aren55555/tap/trc       # macOS
winget install aren55555.trc                # Windows (or Scoop, or the .msi)
sudo apt install ./trc_amd64.deb            # Debian/Ubuntu, from the releases page
trc join https://board.example.com/join/7F3K-Q9XM-2HDP
```

`trc join` creates your key if needed, asks for a display name, installs the
background service, and opens your browser to save a passkey for the web UI.

## Privacy

Only token counts leave your machine: tool, raw model ID, token type, hourly
bucket (UTC) and count. Prompts, code, file paths, project names and session
content are never sent. Data goes only to leaderboards you've joined.

## Self-hosting

Anyone can run a leaderboard:

```console
trc-server init --name "Acme Engineering" --url https://board.example.com \
                --disk-budget 200MB   # prints a one-time owner invite
trc-server run                        # gets a certificate from Let's Encrypt
```

Or with the container image (data in the `trc-data` volume):

```console
docker run --rm -v trc-data:/data ghcr.io/aren55555/trc-server \
    init --data /data --name "Acme Engineering" --url https://board.example.com --disk-budget 200MB
docker run -d --restart unless-stopped -v trc-data:/data \
    -p 443:443 -p 7443:7443 ghcr.io/aren55555/trc-server
```

`trc-server` binaries for macOS, Linux and Windows are on the
[releases page](https://github.com/aren55555/token-rack-city/releases).
The web UI is served on port 443 and the gRPC API on 7443. With your own
certificate, pass `--tls-cert` and `--tls-key`. Every member's usage is signed
by their own key, so the host can't fake or edit it.

A leaderboard instance *is* the group, and its owner decides who joins.

## Development

Tools are pinned with [mise](https://mise.jdx.dev): run `mise install` once in
the repo to get Go, buf and the protobuf generators.

```console
mise run test     # all tests, with the race detector
mise run lint     # gofmt + go vet
mise run proto    # buf lint, Google api-linter, regenerate protocol/gen
mise run fuzz     # fuzz the log and config parsers and sign-in links

cd client && go run ./cmd/trc status    # your collected usage
```

`trc daemon` runs the background reporter in the foreground; `trc service
install | uninstall | status` manages it as a login service. Joining a
board installs the service; pass `--no-service` (or set
`TRC_NO_SERVICE=1`) when trying things out. `trc open` opens the board in
your browser, signed in; `--print` prints the one-time link instead.

[docs/RELEASING.md](docs/RELEASING.md) covers releases: GoReleaser builds
the archives, packages, cask, manifests and container image from a tag.

The repo is a Go workspace of three modules: `client/` (`trc`), `server/`
(`trc-server`) and `protocol/` (`.proto` files, generated code, and the
signing and key-chain code both share). The client may only depend on the
standard library, Google's Go modules and klauspost/compress;
`TestDependencyAllowlist` enforces this.

Set `TRC_HOME` to a scratch directory to try `trc` without touching your real
identity. To try a board locally:

```console
cd server && go run ./cmd/trc-server init --data /tmp/board --name Test \
    --url http://localhost:8080 --disk-budget 50MB
go run ./cmd/trc-server run --data /tmp/board &
cd ../client && TRC_HOME=/tmp/trc go run ./cmd/trc join --no-service <owner invite URL>
```

Use `localhost` rather than `127.0.0.1`: passkeys need a name, not an
address. To look at the web UI with a year of made-up usage:

```console
cd server && TRC_WEB_DEMO=localhost:8099 go test -run TestDemo -timeout 0 ./internal/web
```

`server/cmd/trc-server/e2e_test.go` does the same with several machines:
joining, inviting, moving a key, rotating it, the daemon pushing new usage,
signing in to the web UI, and leaving.

To share a log sample for a parser bug, run `trc debug scrub <file>`. It keeps
only the fields trc reads (types, timestamps, IDs, models and token counts) and
drops all prompts, code and paths.

## Contributing

Contributions are welcome under the
[Developer Certificate of Origin](https://developercertificate.org/): sign off
your commits with `git commit -s`.

## License

Copyright (C) 2026 Aren Patel

This program is free software: you can redistribute it and/or modify it under
the terms of the GNU Affero General Public License as published by the Free
Software Foundation, either version 3 of the License, or (at your option) any
later version.

This program is distributed in the hope that it will be useful, but WITHOUT ANY
WARRANTY; without even the implied warranty of MERCHANTABILITY or FITNESS FOR A
PARTICULAR PURPOSE. See the GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License along
with this program (see [LICENSE](LICENSE)). If not, see
<https://www.gnu.org/licenses/>.

SPDX-License-Identifier: `AGPL-3.0-or-later`

### Additional terms (AGPL v3, Section 7(b))

As permitted by Section 7(b) of the GNU Affero General Public License v3, the
following attribution requirement applies to this program and all works based
on it:

> Any modified or redistributed version of this program, including versions
> made available to users over a network, must preserve the following
> attribution in its user interface (for example, a footer, an "About" screen,
> or the `--version` output of command-line or daemon components) and in any
> reporting output it generates:
>
> **Powered by token-rack-city — © 2026 Aren Patel —
> <https://github.com/aren55555/token-rack-city>**
