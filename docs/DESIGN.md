# token-rack-city design

Status: **draft**. This document records design decisions made before any code
was written. Items marked **TBD** are open; see
[Open questions](#open-questions).

## 1. Goals

- Let people compare AI coding-tool token usage with groups they choose (work
  colleagues, friends) on leaderboards anyone can self-host.
- Work across tools: Claude Code and Codex at launch, with others added through
  adapters.
- Send **only token counts**. No prompts, code, file paths or project names
  ever leave the machine.
- Keep the client tiny, quiet and portable: macOS, Linux and Windows, amd64
  and arm64.
- Use an open, documented protocol so others can write their own clients and
  servers.

### Non-goals

- **Preventing fabricated numbers.** A modified client can always lie. Trust
  comes from the group: each instance is a group, and its owner chooses who
  joins and can remove members. Servers do no plausibility checks.
- **Plan quota percentages** (e.g. "5-hour limit at 80%"). They depend on each
  person's plan, so they can't be compared, and they aren't in local logs.
- **Rendering boards in the terminal.** The CLI never draws a board. In
  hosted groups it sends you to the always-on peer's web UI. In peer-only
  groups (v2, see [section 12](#12-peer-to-peer-v2)) `trc` serves the web UI
  on localhost.

## 2. Components

| Component | What it is | Dependencies |
|---|---|---|
| `trc` | Headless daemon and CLI: onboarding, keys, status, pushing usage | Go standard library, Google's Go modules (`google.golang.org/grpc`, `google.golang.org/protobuf`, `golang.org/x/*`: `crypto/ssh` to import OpenSSH keys, `term` for passphrase prompts, `sys/windows` for file access lists) and `github.com/klauspost/compress` (zstd, for compressed Codex logs) only, enforced by `TestDependencyAllowlist` |
| `trc-server` | Leaderboard instance: gRPC API, storage, web UI | The above + `go.etcd.io/bbolt`, `github.com/go-webauthn/webauthn`, `golang.org/x/crypto/acme/autocert` |
| `protocol/` | `.proto` definitions; these files are the protocol spec | protobuf / gRPC |

### Repository layout

A monorepo with three Go modules tied together with `go.work`, so the client's
`go.mod` never lists server dependencies:

```
client/     # trc
server/     # trc-server
protocol/   # .proto files + generated Go code
docs/
```

- **Go versions:** the latest two Go releases, matching Go's own support policy.
- **Proto checks:** `buf` (style and breaking-change detection) and Google's
  `api-linter` (AIP rules) run in CI.

## 3. Identity and keys

- **Key type:** Ed25519 only, including keys you bring yourself.
- **Identity:** the fingerprint of your *first* key: the first 160 bits of the
  key's SHA-256 hash, written as 32 lowercase base32 characters (for example
  `pozfcq37ul3qy3i23syjdwnkka7vpytn`). Every key has a fingerprint in the same
  form, its key ID.
- **Rotation chain:** a list of keys, oldest first; the last is current. Each
  link is signed by the previous key and by the link's own key, which proves
  its holder has the private key. Both signatures cover a context string, the
  identity ID, the previous public key, the new public key and the link's
  creation time in seconds. Verification checks every signature, that times
  never go backwards and that no key repeats, and accepts at most 256 links.
  The chain code is in `protocol/identity`, shared by `trc` and `trc-server`.
  - **Servers** identify a member by the first *public key*, not by the first
    link: importing the same key on two machines gives two first links with
    different times. A server keeps the longest chain it has seen and refuses
    keys that were rotated away.
- **One identity on every instance.** Work and home instances see the same
  identity.
- **Storage:** `<trc home>/identity.json` holds the private key (PKCS #8) and
  the chain, written atomically.
  - **Unix:** the file is `0600` in a `0700` directory. Like OpenSSH, `trc`
    refuses to use a key file that other users can read or write.
  - **Windows:** a protected access list grants only the current user access
    (`golang.org/x/sys/windows`).
  - The standard library can't reach OS keychains.
- **Rotation:** manual, with `trc key rotate`. `trc status` warns once a key
  is older than 1 year by default; the instance owner can change this. Your
  other machines keep the old key, which stops working once a leaderboard
  sees the rotation. Move the new key to them with export and import (or
  `trc key send`).
- **No recovery.** A lost key means starting over with a new identity.
  `trc init` says so and suggests an export. Instead, keys are easy to carry
  between machines:
  - **Bring your own key:** `trc key import` (or `trc init --import`) reads
    an Ed25519 key in PKCS #8 PEM, which is what 1Password's `op read`
    returns for an SSH key, or in OpenSSH format, with or without a
    passphrase:
    `op read "op://Private/trc/private key" | trc key import`. A bare key
    starts a chain at import time; importing it on another machine gives the
    same identity.
  - **Transfer through a leaderboard you've joined:** `trc key receive` on the
    new machine creates a temporary X25519 key pair and shows a code that
    includes a hash of its public half. `trc key send <code>` on the old
    machine checks the receiver's key against that hash and encrypts the
    identity key to it (X25519 + AES-GCM). The server only passes along
    ciphertext and can't impersonate the receiver. This needs the relay, so
    it ships with the server (M3).
  - **Export and import:** `trc key export` writes a PEM block,
    `TRC ENCRYPTED IDENTITY`, that holds the private key *and* the chain, so
    the identity survives earlier rotations. PBKDF2-HMAC-SHA256 with 600,000
    iterations (OWASP's 2023 guidance) derives an AES-256-GCM key; the salt,
    iteration count and nonce are PEM headers. Passphrases need at least 12
    characters, since the file can be attacked offline. Import accepts
    100,000 to 10,000,000 iterations. `trc` won't replace a different
    identity without `--replace`, or roll back to an older key of the same
    identity.
  - Passphrases are read from the terminal without echo
    (`golang.org/x/term`), or from `--passphrase-file` in scripts.

## 4. Collecting usage (`trc`)

### Sources

- **Adapters:** a built-in adapter per tool. v1 ships **Claude Code** and
  **Codex**.
  - Claude Code: `~/.claude*/projects/**/*.jsonl`, or
    `$CLAUDE_CONFIG_DIR/projects` if set. This includes subagent transcripts
    in `<session>/subagents/`. Verified against real transcripts:
    - Usage is on `assistant` lines in `message.usage`: `input_tokens`,
      `output_tokens`, `cache_read_input_tokens`,
      `cache_creation_input_tokens` (split into `cache_creation.ephemeral_5m`
      and `ephemeral_1h`), and `output_tokens_details.thinking_tokens`. The
      top-level `timestamp` gives the hour.
    - **Each response is logged once per content block**, with the same
      `message.id` and `requestId` on every copy. In a sample of 73 files,
      10,849 usage lines held 4,920 unique responses, so counting every line
      would overstate usage 2.2×. Responses are counted once per
      `message.id`/`requestId` pair; if a later copy reports larger numbers
      (a streaming update), only the increase is added.
    - Lines with the model `<synthetic>` are generated locally, not API
      calls, and are skipped.
  - Codex: JSONL "rollout" files at
    `$CODEX_HOME/sessions/YYYY/MM/DD/rollout-<timestamp>-<uuid>.jsonl`
    (`CODEX_HOME` defaults to `~/.codex`). These are readable with the
    standard library, so we don't need the SQLite logs ClaudeBar reads.
    - Usage is in `event_msg` lines with `payload.type == "token_count"`.
      `payload.info.total_token_usage` holds running totals for the session.
      `last_token_usage` holds the latest response's counts. Both have
      `input_tokens`, `cached_input_tokens`, `output_tokens`,
      `reasoning_output_tokens` and `total_tokens`. `payload.info` can be
      `null`.
    - The model isn't on the `token_count` event. It comes from the most
      recent `turn_context` line (`payload.model`).
    - Count increases in the **session's** cumulative `total_token_usage`
      (session ID from the `session_meta` line). Events whose total doesn't
      exceed the session's previous total are skipped. This keeps resumed
      sessions, whose new files replay earlier events, from being counted
      twice, whichever file is read first.
    - OpenAI-style counts are converted: `input_tokens` includes
      `cached_input_tokens`, so input = input − cached and cache_read =
      cached.
    - The format has changed between Codex releases, and these field paths
      come from community write-ups, not an official schema. The parser
      tests should include samples from several Codex versions.
    - Some setups may compress rollouts as `.jsonl.zst`. The standard
      library can't read zstd (Go's own decoder is internal to the standard
      library), so the client allows `github.com/klauspost/compress/zstd`.
- **Script adapters: not in v1.** Only the built-in Claude Code and Codex
  adapters ship. A later version will add user-supplied adapters modeled on
  tddworks/ClaudeBar's extensions: a manifest plus a script that prints
  usage records.

### Watching

- Native file-change events through `syscall`: inotify (Linux), kqueue
  (macOS), `ReadDirectoryChanges` (Windows).
- A **polling fallback** that checks file sizes and modification times every
  30–60 seconds, for network filesystems and as a safety net.
- **Incremental:** the daemon stores a byte offset per file and reads only
  what's new.
- **Deduplication on each machine** by message or request ID. Resumed sessions
  copy earlier messages into new files.
- **The daemon keeps its own totals.** Tools delete old transcripts (Claude
  Code after 30 days by default).
- **Budget:** under 15 MB of memory and about 0% CPU when idle. CI enforces
  this.

### What is sent

One record shape for every tool:

```
(tool, model_id, token_type, hour_bucket_utc) → count
token_type ∈ {input, output, cache_read, cache_write, reasoning}
```

- **Token types don't overlap, except reasoning.** `input` is uncached input
  only. `reasoning` is a *subset* of `output`, since both Anthropic thinking
  tokens and OpenAI reasoning tokens are reported and billed as output, so it
  must never be added to `output`.
- **Local state:** `trc` keeps read positions, deduplication entries and its
  running totals in `<trc home>/state/usage.json`, written atomically. trc
  home is `$TRC_HOME`, else `$XDG_CONFIG_HOME/trc`, else `%AppData%\trc` on
  Windows and `~/.config/trc` elsewhere. Deduplication entries are kept for
  400 days. A file is read from the start again if it shrinks or its first
  bytes change; deduplication makes that harmless.

- **Model IDs are sent raw.** The server maps them to model families and
  prices, so grouping improves without upgrading daemons.
- **Running totals per device:** each install has its own random device
  stream ID, and the server adds the streams together. A retried or late push
  never double-counts.
- **No server-side deduplication across devices.** Claude Code has no
  built-in transcript sync; each machine's `~/.claude/projects` only holds
  that machine's sessions (there is an open feature request for cloud sync).
  Duplicates can still come from users' own syncing or migration:
  - **Sync tools** (Syncthing, Dropbox, iCloud) syncing `~/.claude`. The docs
    must warn against this.
  - **Moving to a new computer** by copying `~/.claude/projects` over, a
    common migration pattern. The new device's daemon would count the copied
    history a second time. Mitigation: when a new device joins an identity
    that already has pushed usage, `trc` **doesn't count existing files** by
    default. It only counts new activity unless the user passes
    `--backfill`.
  - If Claude Code adds cloud sync later, this decision needs revisiting.
- **Push timing:** after a change, wait for about 60 seconds of quiet (at most
  5 minutes during constant activity), then push.
- **Offline:** totals are queued on disk and sent when the leaderboard is
  reachable again.
- **Every leaderboard you join gets all of your usage.** Nothing is published
  until you explicitly join one.
- **Self-reporting:** only trc's version and OS, in a request header.

## 5. Protocol

- **gRPC + protobuf**, designed according to
  [Google's API Improvement Proposals](https://google.aip.dev) (AIPs).
  - Resources such as `members/{member}` and `invites/{invite}`.
  - Standard methods plus custom methods such as `members/{member}:rotateKey`.
  - The major version is in the package name (`trc.v1`, AIP-185).
  - AIP-155 request IDs make pushes and joins safe to retry.
- **Authentication:** each call carries a signature in gRPC metadata. Ed25519
  signs the method name, a timestamp, a nonce and a hash of the serialized
  request. A server-side interceptor verifies it. Rate limits are per key ID.
- **Signed records:** besides signing each call, the device key signs each
  push batch of usage records. The server stores that signature with the
  data, so anyone holding the data can check where it came from, without
  trusting the server that stored it. This makes later mirroring between
  instances, checkable exports and a peer-to-peer mode possible. Each
  device's streams are running totals that only grow, so copies merge by
  taking the larger value per stream (a grow-only counter, or CRDT), whoever
  relays them and in whatever order. The cost is one 64-byte Ed25519
  signature per batch.
- **`GetInstance`** returns the instance's display name, owner, member count
  and `web_uri`. `trc` caches this and refreshes it on each push.
- **Read API:** TBD (deferred). It will follow AIP-158 pagination and AIP-160
  filtering. Reads are for members only.

## 6. Leaderboard server (`trc-server`)

`trc-server` is the group's **always-on peer**. It speaks the same protocol as
every `trc` (see [section 12](#12-peer-to-peer-v2)) and adds a public address,
a web UI with passkeys, and storage within a disk budget. Every record it holds
is signed by the device that produced it, so the host can't fake or edit
anyone's data. It is a convenience the group can stop using at any time, not a
trusted authority.

### Instances and membership

- **The instance is the group.** Members can see each other; there are no
  public boards or friend lists.
- **Setup:** `trc-server init` prints a one-time owner invite.
- **A single owner.** There's no admin-promotion command.
- **Display names** are chosen per instance when joining.
- **Leaving or removal:** the owner sets the policy. Deleting the member's
  data is the default; the alternative is keeping it frozen as inactive.

### Invite flow

1. The owner clicks **Invite** in the web UI, or runs `trc admin invite`. Each
   invite is a URL such as `https://board.example.com/join/7F3K-Q9XM-2HDP`.
   - Defaults: **single-use**, expires after **7 days**. `--uses` and
     `--expires` change this.
   - The server stores only a hash of each code.
   - `trc admin invite list` and `revoke` manage outstanding invites.
2. The invitee opens the URL. The page shows who invited them, the privacy
   promise, and **one install-and-join command for their OS** (brew, winget or
   apt). The page then waits.
3. `trc join <url>`:
   1. creates a key if none exists,
   2. shows the instance's name and asks for a display name,
   3. sends `JoinInstance` signed with the new key (proving the invitee holds
      it; the code is used up in a single transaction),
   4. installs the background service,
   5. opens the browser with a short-lived, single-use enrollment link signed
      with the key.
4. The browser registers a **passkey** for that member.

Later sign-ins on the same browser use the passkey alone. A new browser or
phone gets its passkey through `trc open`. `trc://` deep links are **not in
v1**; macOS would require a signed, notarized .app bundle.

### Storage

- **Engine:** bbolt, with **one file per time period**: daily files of hourly
  data and monthly files of daily totals.
- **Downsampling:** a background job sums each day's hourly file into the
  monthly daily-totals file, then deletes the hourly file.
- **Disk budget:** required, with no default. `trc-server init` won't start
  without it (e.g. `--disk-budget 200MB`). Rough guide: each member produces
  about 10 KB of hourly data per day, and daily totals are about 24× smaller.
  So 200 MB holds about 90 days of hourly data for 100 members, plus years of
  daily totals. Before each write, the server deletes the oldest files until
  the data fits. It deletes whole files, so space is freed
  immediately and bbolt's "file never shrinks" problem doesn't arise.
  Recommended headroom: keep the budget to 80–85% of the disk.
- **Oldest data query:** the server can report the oldest date it still holds
  at each level of detail.

### Pricing

The server downloads the [LiteLLM](https://github.com/BerriAI/litellm) model
catalog daily. It uses it to map model IDs to families and to estimate cost.

### Networking and packaging

- A single binary that obtains its own TLS certificates (`autocert`).
- **Separate ports** for gRPC and the web UI. The web URL is advertised
  through `GetInstance`.

## 7. Web UI

- **Built with** server-rendered `html/template` and SVG charts. Every page
  works without JavaScript; JS only adds things like tooltips.
- **Style:** neon "Rack City" arcade. Dark and light modes (light is a
  "daytime arcade" with darker, saturated accents so contrast holds). Works on
  mobile. Instances can't customize branding.
- **Freshness:** pages render fresh data when loaded. There are no live
  updates.
- **Time windows are rolling:** e.g. 7d means the last 168 hours.
- **Views:**
  - **Leaderboard table:** ranked by a chosen metric and period. The default
    is **output tokens over 7 days**.
  - **Member profile:** token distribution by model, 30-day trend, 52-week
    heatmap, and a per-tool breakdown.
  - **Head-to-head compare:** overlay two or more members.
  - **Instance overview:** group totals, model and tool share, and activity by
    hour of day.
- **Sign-in:** passkeys (WebAuthn).

## 8. CLI

The command surface is a sketch. Each step of `trc init` is also its own
command.

| Command | Purpose |
|---|---|
| `trc init` | Guided setup: create or import a key, optionally join, install the service, show status |
| `trc join <invite-url>` | Join a leaderboard (creates a key if needed) |
| `trc open [me \| compare <member>…]` | Open the board in your browser and print the URL; enrolls a passkey on a new browser |
| `trc status` | Joined leaderboards, last push, queued data, key age |
| `trc key show \| rotate \| export \| import \| send \| receive` | Key management and moving keys between machines |
| `trc service install \| uninstall` | launchd agent (macOS), systemd user unit (Linux), scheduled task at logon (Windows) |
| `trc daemon` | Run in the foreground |
| `trc admin invite [list \| revoke]`, `trc admin remove` | Owner commands (signed calls) |
| `trc-server init` | Create an instance and print the owner invite |

- **Config file:** TOML, read with our own minimal parser (standard library
  only). It's mostly written by `trc` commands.

## 9. Distribution

- **Channels:** GitHub Releases (macOS, Linux and Windows, each on amd64 and
  arm64), a Homebrew tap (`aren55555/tap/trc`), apt/deb and rpm packages, and
  winget/Scoop.
- **Verification:** SHA-256 checksums, signed with keyless Sigstore/cosign in
  GitHub Actions, plus a record of how each release was built.

## 10. Testing

- **Parsers:** a corpus of real transcript snippets, scrubbed of content, for
  each tool and version, with expected outputs. A `trc debug scrub` command
  lets users contribute new samples safely.
- **Unit tests:** on macOS, Linux and Windows CI runners, including the
  file-watching code for each OS.
- **Footprint check:** the daemon must stay under the idle memory and CPU
  budget.
- **End-to-end:** a real `trc-server` with several `trc` clients covering
  join, push, rotation, transfer through a leaderboard, and checking the
  board's output.
- **Fuzzing:** transcript parsers, the TOML parser, and signature
  verification.

## 11. Contributing and license

- **Contributions:** DCO sign-off (`git commit -s`).
- **License:** AGPL-3.0-or-later, plus a Section 7(b) attribution term. See
  the [README](../README.md#license).

## 12. Peer-to-peer (v2)

**Goal:** a group should work without anyone running a server, without a
trusted host, and should survive any single member leaving.

**Plan:** one protocol, in which every node is a peer, from v1 on. v1 ships
only the always-on peer (`trc-server`). Peer-only groups follow in v2.

- **Data:** each device's signed records form an append-only log. Peers
  exchange whatever the other is missing when they connect. Totals only grow,
  so merging copies gives the same result regardless of who relays what or in
  which order. Prior art: Secure Scuttlebutt, Hypercore.
- **Every member holds the whole group's data.** The board survives as long
  as any member does.
- **Discovery: members bootstrap each other.** An invite lists the addresses
  of reachable members, and peers share known addresses with each other. No
  public DHT is used, so members' IP addresses are never published publicly.
- **Connecting** follows the browser (WebRTC/ICE) model, with no port
  forwarding and no UPnP or NAT-PMP. trc never changes router settings.
  1. A **reachable member** passes the two peers' connection details to each
     other and tells each peer its public address. It plays the roles of
     WebRTC's signaling server and STUN server, so no outside service is
     involved.
  2. The peers swap candidate addresses (local network and public) and
     **hole-punch** by sending UDP packets to each other at the same time.
  3. On the punched UDP socket they open a **QUIC** connection
     (`github.com/quic-go/quic-go`, added to the v2 client allowlist) and
     run gRPC over QUIC streams.
- **Peer authentication:** **mutual TLS with key-derived certificates.** Each
  peer presents a self-signed certificate made from its Ed25519 identity key,
  and the other side checks that key against the owner-signed member list
  (the approach libp2p uses). QUIC's built-in TLS 1.3 handles this directly.
  Always-on peers keep autocert TLS and v1's signed call metadata for the
  connections that come through their public domain.
- **No relays.** When hole punching fails (e.g. both peers are behind strict
  NAT on a mobile carrier or corporate network), the peers get each other's
  data through other members, which is safe because every record is signed.
  - Consequence: **a peer-only group needs at least one reachable member**,
    someone with a public address or a forwarded port. Groups behind
    corporate networks will in practice need an always-on peer.
- **Viewing:** `trc` serves the board at `http://localhost` from its own copy,
  reachable from that machine only. No passkeys are needed there. Phones
  can't view a peer-only board. (WebRTC would let phone browsers join as
  peers, but was rejected as too heavy.)
- **Membership:** the owner's key signs the member list, and every peer
  enforces it.
  - **Invites:** the owner signs invites that are valid for **N keys**, until
    they expire or are revoked. The owner can issue as many as needed.
    Without a coordinator, single use can't be enforced. Hosted groups keep
    single-use invites, enforced by the always-on peer.
  - **Removal:** peers stop accepting the removed key's new records. **Its
    existing data can't be deleted from other members' copies.** Hosted
    groups keep delete-on-leave on the always-on peer.
- **Freshness:** a peer-only board is only as current as the last time you
  connected to a member who had new data.

## Open questions

1. **Codex format check:** confirm the `token_count` and `turn_context` field
   paths against the `openai/codex` source code and real files.
2. **Read API** (deferred): its shape, and whether to offer a
   Prometheus-compatible query endpoint later.
3. **Script adapters** (after v1): manifest format, output schema, how they
   run, and how users enable them, following ClaudeBar's design.
4. **Storage sizing:** measure actual bytes per member per day in bbolt, to
   check the estimate in [Storage](#storage).
5. **v2 client footprint:** in peer-only mode `trc` also stores the whole
   group's data, syncs and serves a web UI. Can it still stay under 15 MB of
   memory when idle? Does it reuse bbolt, which would add a client
   dependency?
6. **v1 protocol readiness:** the v1 `.proto` design must already cover
   log-exchange sync between peers, so v2 doesn't need a new major version.
