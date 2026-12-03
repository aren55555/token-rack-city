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
| `trc-server` | Leaderboard instance: gRPC API, storage, web UI | The above + `go.etcd.io/bbolt`, `github.com/go-webauthn/webauthn` (and its own dependencies), `golang.org/x/crypto/acme/autocert`; tests also use `github.com/fxamacker/cbor` (already a go-webauthn dependency) for a software passkey |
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
  - **Transfer through a leaderboard you've joined:**
    `trc key receive <board-url>` on the new machine creates a temporary
    X25519 key pair and shows a code that includes a hash of its public half.
    `trc key send <code>` on the old machine checks the receiver's key
    against that hash and encrypts the identity, chain included, to it
    (X25519 + HKDF + AES-GCM). The server only passes along ciphertext and
    can't impersonate the receiver. The new machine then reconnects to the
    board as the same member. Details in [section 5](#5-protocol).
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

- **Native file-change events** through `syscall` and `golang.org/x/sys`
  (`client/internal/watch`). An event only says "something changed"; the
  indexer finds out what by comparing sizes and modification times.
  - Linux: inotify on every directory under the roots, adding new
    directories as they appear.
  - macOS: kqueue, which needs a descriptor per watched item. It watches
    every directory (new and removed files) and each file changed in the
    last 24 hours (appends), at most 2,048 items. Tools append to the
    sessions they're running, and a new session is a new file.
  - Windows: one recursive `ReadDirectoryChangesW` per root.
  - Other systems: polling only.
- A **polling fallback** that fingerprints file sizes and modification
  times: every 5 minutes when events cover everything, every minute when
  they don't (no watcher, or over the macOS cap). It also notices new roots,
  such as a first Codex session, and watches them.
- **Incremental:** the daemon stores a byte offset per file and reads only
  what's new.
- **Deduplication on each machine** by message or request ID. Resumed sessions
  copy earlier messages into new files.
- **The daemon keeps its own totals.** Tools delete old transcripts (Claude
  Code after 30 days by default).
- **Budget:** under 15 MB of memory and about 0% CPU when idle.
  `TestDaemonFootprint` enforces it in CI on macOS (physical footprint, as
  Activity Monitor shows it), Linux (anonymous resident memory) and Windows
  (private working set). Measured on the test fixtures in CI: 7.3 MB on
  macOS, 2.3 MB on Linux and 3.4 MB on Windows. On macOS, 11.5 MB after scanning a month of
  real transcripts, with no measurable CPU over 30 idle seconds. The daemon
  loads the usage state only during a scan, returns the memory afterwards,
  and runs on at most two processors (fewer threads, each with a stack).
- **Locking:** the daemon and `trc` commands that change trc's files take an
  exclusive lock (`state/lock`), so they never interleave. Commands hold it
  briefly; the daemon waits up to 30 seconds for it. A second lock
  (`state/daemon.lock`) allows one daemon per trc home. `trc status` reads
  the daemon's status from `state/daemon.json`.

### Background service

`trc service install` (and `trc join`) runs `trc daemon` from login,
without administrator rights (`client/internal/service`):

| OS | How | Where |
|---|---|---|
| macOS | launchd agent, `ProcessType` Background, restarted if it crashes | `~/Library/LaunchAgents/io.github.aren55555.trc.plist` |
| Linux | systemd user unit, `Nice=10`, idle I/O priority, restarted on failure | `~/.config/systemd/user/trc.service` |
| Windows | Task Scheduler task at the user's logon, below-normal priority, restarted on failure | task `token-rack-city` |

- The service runs the `trc` on `PATH` if it's the same program (a package
  manager's symlink survives upgrades), else the running program's path.
  It refuses `go run` and test builds.
- Service managers start programs with a minimal environment, so
  `TRC_HOME`, `XDG_CONFIG_HOME`, `CLAUDE_CONFIG_DIR` and `CODEX_HOME`, if
  set, are passed as `--setenv` arguments. One mechanism covers all three
  systems; Task Scheduler can't set environment variables.
- The daemon logs to `<trc home>/state/daemon.log`, kept under 2 MiB (the
  current file and one older one); launchd and Task Scheduler don't rotate
  logs.
- On Windows, a console program started at logon gets a console window.
  Releases therefore also ship `trcw.exe`, the same program built as a
  Windows GUI program, and the service runs it when it's beside `trc.exe`.
  Plain `trc.exe` (e.g. built from source) closes its console
  (`FreeConsole`) when it's the window's only process, so a window flashes
  briefly at logon.
- A second daemon exits successfully, so a service manager doesn't keep
  restarting it.
- **Upgrades:** on macOS and Linux the daemon checks every minute whether
  the file it was started from (the package manager's symlink or path) was
  replaced. If so, it stops cleanly and `exec`s the new version in the same
  process, so the service manager sees no change. On Windows a running
  program's file can't be replaced: the MSI stops the task before
  installing and starts it after, and Scoop or winget users run
  `trc service stop` and `start` around an upgrade.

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
    history a second time. Mitigation: when a device joins a board where its
    identity already has usage (the member has a last report time), `trc`
    **only reports hours from the moment it joined**, recorded as `since` in
    its config. `--backfill` reports everything.
  - If Claude Code adds cloud sync later, this decision needs revisiting.
- **Push timing** (`client/internal/daemon`): the daemon scans and pushes
  at startup. After a change it waits for 60 seconds of quiet, but at most
  5 minutes after the first change during constant activity, then scans.
  It pushes only if the scan found new usage or a board's last push failed,
  so an idle machine makes no network calls.
- **Offline:** totals stay on disk. A failed push is retried after 1 minute,
  doubling to at most 30 minutes, and the next change also retries.
- **Every leaderboard you join gets all of your usage.** Nothing is published
  until you explicitly join one.
- **Pushing** (`trc push`, and the daemon after each scan):
  `trc` turns its running totals into one record per hour, and sends only
  the hours whose counts changed since the board last accepted them (a hash
  per hour in `<trc home>/state/push/<board>.json`), signed at send time,
  500 per call. Progress is saved after each call. Every push also makes one
  signed `GetMember` call, so a removed membership or a rotated-away key
  shows up even when there's nothing new. If the local key chain is longer
  than the board has seen, `trc` sends the rotation first.
- **Device ID:** random, in `<trc home>/state/device-id`, so it isn't
  copied along with the identity.
- **Self-reporting:** only trc's version and OS, in the gRPC user agent.

## 5. Protocol

- **gRPC + protobuf**, designed according to
  [Google's API Improvement Proposals](https://google.aip.dev) (AIPs), in
  `protocol/proto/trc/v1`. `buf lint` and Google's `api-linter` both pass;
  the few rules turned off say why in the file.
  - The major version is in the package name (`trc.v1`, AIP-185).
  - AIP-155 request IDs on joins and pushes. Both are idempotent anyway:
    joining twice returns the same member, and records only grow.
- **Services:**

  | Service | Methods | Who can call |
  |---|---|---|
  | `InstanceService` | `GetInstance` | anyone (no signature) |
  | | `JoinInstance` (`instance:join`) | the holder of the request's key chain |
  | `MemberService` | `GetMember`, `ListMembers` | members |
  | | `DeleteMember` | the member (leaving) or the owner |
  | | `RotateMemberKey` (`members/*:rotateKey`) | the holder of the new chain's key |
  | `InviteService` | `CreateInvite`, `GetInvite`, `ListInvites`, `DeleteInvite` | the owner |
  | `UsageService` | `GetDevice`, `ListDevices` | members |
  | | `ReportUsage` (`members/*/devices/*:reportUsage`) | the member, for their own devices |
  | `KeyTransferService` | `CreateKeyTransfer`, `GetKeyTransfer` | anyone (the ID is the secret) |
  | | `SealKeyTransfer` (`keyTransfers/*:seal`) | members |

- **Resources:** `instance`, `members/{member}` (the member ID is the
  identity ID, so it's the same on every instance),
  `members/{member}/devices/{device}`, `invites/{invite}` and
  `keyTransfers/{key_transfer}`.
- **Finding the API:** an invite URL names the web UI. The web server serves
  `/.well-known/token-rack-city`, a JSON document with the gRPC `host:port`
  and whether it uses TLS (`protocol/discovery`).
- **Authentication** (`protocol/callsig`): each call carries the key ID, a
  timestamp, a random 16-byte nonce and an Ed25519 signature in gRPC
  metadata. The signature covers a context string, the method, the
  timestamp, the nonce and the SHA-256 of the request bytes.
  - The client encodes requests deterministically and hashes that encoding.
    The server hashes the bytes it *received*, in its codec, before decoding
    them. So the check never depends on two programs encoding a message the
    same way, which protobuf doesn't promise across versions.
  - Timestamps must be within 5 minutes of the server's clock, and nonces
    are remembered for 10 minutes, so calls can't be replayed.
  - The server refuses keys that were rotated away, with a message saying
    to import the current key, and members who left.
  - **Rate limits:** a token bucket per key (2 calls/s, bursts of 60, enough
    for a first push of a year of hours), and per IP address for unsigned
    calls and joins (1/s, bursts of 20). Anyone can make a new key, so the
    address limit is what slows invite-code guessing.
- **Signed records** (`protocol/record`): usage travels as **hour records**,
  a device's running totals for one UTC hour, each signed by the member's
  key. The signature covers a canonical encoding (context, member, device,
  hour, then the counts sorted by tool, model and token type), not protobuf
  bytes, so anyone holding a record and the member's key chain can check it
  however it was stored or relayed. Records only grow: a record replaces the
  stored one for the same device and hour only if no count went down, so
  copies merge by keeping the larger record, in any order (a grow-only
  counter, or CRDT). The cost is one 64-byte signature per hour per device.
  The server re-checks every signature and stores it with the record.
- **`GetInstance`** returns the display name, web URL, owner, member count
  and leave policy, without a signature, so `trc join` can show what you're
  joining.
- **Key transfer** (`protocol/transfer`): the receiving machine creates a
  transfer with a temporary X25519 public key and shows a code: the
  transfer ID and the first 64 bits of a hash of that key, like
  `mfrgg2lomfrgg-nbswy3dpnbswy`. The sending machine checks the receiver's
  key against the hash, so the instance can't substitute its own, then
  seals the identity to it (X25519, HKDF-SHA256, AES-256-GCM, bound to the
  transfer's name). Transfers live in the server's memory for 10 minutes
  and can be sealed once.
- **Sign-in links** (`protocol/signin`): `trc open` signs a link to the
  web UI with the member's current key:
  `<web URL>/signin/link?m=<member>&k=<key ID>&t=<unix>&n=<nonce>&p=<path>&s=<signature>`.
  The signature covers a context string, the web URL, the member, the key
  ID, the path to open, the time and a random 16-byte nonce, so a link
  can't be moved to another instance, member or page. The server accepts a
  link once, within 5 minutes of its time, signed by the member's current
  key; paths must stay on the site.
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
- **Setup:** `trc-server init --name … --url … --disk-budget …` creates the
  data directory and prints a single-use owner invite.
  `trc-server owner-invite` prints a new one if it was lost before the owner
  joined.
- **A single owner.** There's no admin-promotion command, and the owner
  can't leave or be removed.
- **Display names** are chosen per instance when joining: 1 to 40
  characters.
- **More devices:** an identity that is already a member joins again with
  just the board's URL, no invite. That's how a second machine finds its
  boards. If its key chain is newer than the instance's, joining applies the
  rotation.
- **Leaving or removal:** `--on-leave` at `init` sets the policy. Deleting
  the member's usage is the default (`delete`); with `keep`, the usage stays
  and the member is marked inactive. An inactive member can rejoin with a
  new invite and keeps their history.

### Invite flow

1. The owner clicks **Invite** in the web UI, or runs `trc admin invite`. Each
   invite is a URL such as `https://board.example.com/join/7F3K-Q9XM-2HDP`.
   - Codes are 12 Crockford base32 characters (60 bits). Lowercase, `O`/`0`
     and `I`/`L`/`1` mix-ups are accepted.
   - Defaults: **single-use**, expires after **7 days** (at most 90 days and
     1,000 uses). `--uses` and `--expires` change this.
   - The server stores only a hash of each code.
   - `trc admin invite list` and `revoke` manage outstanding invites.
2. The invitee opens the URL. The page shows who invited them, the privacy
   promise, and the `trc join` command. (A per-OS install-and-join command,
   brew, winget or apt, comes with packaging.)
3. `trc join <url>`:
   1. creates a key if none exists,
   2. shows the instance's name and asks for a display name,
   3. sends `JoinInstance` signed with the new key (proving the invitee holds
      it; the code is used up in a single transaction),
   4. pushes the device's usage,
   5. installs the background service, unless it's already installed or
      `--no-service` (or `TRC_NO_SERVICE=1`, for packagers and tests) says
      not to. Failing to install only warns.
   6. opens the board in the browser with a sign-in link (see
      [section 5](#5-protocol)), unless `--no-open` or `TRC_NO_BROWSER=1`
      says not to, or there's no display (Linux without `DISPLAY` or
      `WAYLAND_DISPLAY`). Otherwise it suggests `trc open`.
4. The browser offers to register a **passkey** for that member.

Later sign-ins on the same browser use the passkey alone. A new browser or
phone gets its passkey through `trc open`. `trc://` deep links are **not in
v1**; macOS would require a signed, notarized .app bundle.

### Storage

- **Engine:** bbolt, with **one file per time period** in the data
  directory: `hourly/YYYY-MM-DD.db` holds a day's signed hour records, and
  `daily/YYYY-MM.db` a month's daily totals. Members, invites and devices are
  in `instance.db`.
- **Disk budget:** required, with no default (e.g. `--disk-budget 200MB`;
  `MB` and `GB` are powers of 1000, `MiB` and `GiB` of 1024; at least 10 MB).
  Rough guide: each member produces about 10 KB of hourly data per day, and
  daily totals are about 24× smaller. So 200 MB holds about 90 days of hourly
  data for 100 members, plus years of daily totals. Recommended headroom:
  keep the budget to 80–85% of the disk.
- **Staying in budget:** after each report and every hour, while the data
  directory is over budget, the server:
  1. downsamples the oldest hourly day older than 35 days (covering the web
     UI's 30-day views),
  2. otherwise deletes the oldest month of daily totals, except the current
     month,
  3. otherwise downsamples the oldest hourly day before today,
  4. otherwise logs that only today's data is left and keeps running.

  It deletes whole files, so space is freed immediately and bbolt's "file
  never shrinks" problem doesn't arise. Hourly detail is kept as long as the
  budget allows.
- **Downsampling** sums an hourly day into its month's file, records that
  the day is done, then deletes the hourly file. Totals are written, not
  added, so repeating an interrupted downsample is harmless, and leftover
  hourly files are removed at startup. Daily totals don't keep signatures,
  since they are sums. Records for a day that was already downsampled are
  refused as too old, and `trc` stops sending them.
- **Oldest data query:** the server can report the oldest date it still holds
  at each level of detail.

### Pricing

`trc-server` estimates what usage would cost at API prices
(`server/internal/pricing`), from the [LiteLLM](https://github.com/BerriAI/litellm)
model catalog.

- **Download:** at startup if the saved copy is over a day old, then daily;
  failures retry hourly. The prices are saved in `<data>/prices.json`, so a
  restart without network keeps them. `--prices-url` points elsewhere, or
  turns downloading off when empty.
- **Lookup:** model IDs are sent raw, so the server tries the ID as is,
  without a bracketed variant (`[1m]`) or a date suffix, and with an
  `anthropic/` or `openai/` prefix.
- **Cost:** input, output, cache-read and cache-write tokens each at their
  price. Reasoning tokens cost nothing extra; they're part of output. A
  model without cache prices bills cached input as input. Views that show
  a cost name the models it leaves out for lack of a price.
- **Families:** the web UI groups dated and variant model IDs under one
  name, e.g. `claude-opus-4-7-20260416` → "Claude Opus 4.7",
  `gpt-5.1-codex` → "GPT-5.1 Codex". Unfamiliar IDs show as they are.

### Networking and packaging

- A single binary. `trc-server run` picks TLS from the instance URL:
  - `https://` with no certificate flags: certificates from Let's Encrypt
    (`autocert`, TLS-ALPN on the web port, which must then be `:443`;
    `--http-listen :80` adds HTTP-01 challenges and a redirect to https).
  - `https://` with `--tls-cert` and `--tls-key`: your own certificate.
  - `http://`: no TLS, for testing or behind a TLS-terminating proxy; the
    server logs a warning.
- **Separate ports** for gRPC (`--grpc-listen`, default `:7443`) and the web
  UI. The discovery document advertises the gRPC address
  (`--grpc-advertise`, default the URL's host with the gRPC port).
- Every web page carries the attribution required by the license's
  Section 7(b) term.

## 7. Web UI

- **Built with** server-rendered `html/template` and SVG charts
  (`server/internal/web`). Every page works without JavaScript; the one
  script adds passkeys, which need it, and tells the server the viewer's
  time zone. Hovering a chart mark shows its value (SVG `<title>`).
- **Style:** Greenback Night, with the Brick and the Tube wordmark
  ([BRAND.md](BRAND.md)). Dark and light modes (light is the day version,
  with deeper steps of the same hues so contrast holds). Works on mobile.
  Instances can't customize branding. Each mode's eight series colors are
  validated as a set: lightness band, chroma, colorblind and normal-vision
  separation of neighbors, and 3:1 contrast on the panel. Brand colors stay
  in the chrome, never in the data.
- **Units:** token counts are shown in racks: 1 rack is a million tokens
  (0.0021, 0.42, 48.2, 1,284, 12.9K). Hovering a mark shows the same.
- **Badges** on the leaderboard, each for the one member who leads at it
  over the period shown: Mayor (most tokens), Big Spender (highest
  estimated cost), Cache Money (biggest share of input read from the cache,
  with at least a rack of input), Night Shift (most tokens between midnight
  and 5 am in the viewer's time zone, from hourly detail) and New in Town
  (joined in the last week).
- **Freshness:** pages render fresh data when loaded. There are no live
  updates.
- **Time windows are rolling:** 24h, 7d, 30d, 90d and 1y, e.g. 7d is the
  last 168 hours. Charts split a window into buckets (hours, quarter days,
  days, two days or weeks). Day boundaries, the heatmap and hour of day use
  the viewer's time zone, from a cookie the script sets (UTC until then);
  downsampled days stay UTC days.
- **Metrics:** output (the default), input, cache read, cache write,
  reasoning, all tokens (input + output + cache, not reasoning again) and
  estimated API cost.
- **Views:**
  - **Leaderboard** (`/`): ranked by a chosen metric and period, default
    output over 7 days, with each member's share of the leader, a trend
    sparkline, top model and last report. Members who left under the keep
    policy appear while they have usage in the period. Ticking members
    opens them in compare.
  - **Member profile** (`/members/{id}`): a card per metric, the trend over
    the period, a breakdown by model family, a 52-week heatmap of days, and
    a table by tool.
  - **Head-to-head compare** (`/compare?m=…&m=…`): up to 8 members as lines
    on one axis, plus a table of every metric.
  - **Instance overview** (`/overview`): group totals, model and tool
    share, and activity by hour of day.
  - **Invites** (`/invites`, owner only): create, list and revoke invites,
    like `trc admin invite`.
  - **You** (`/account`): your passkeys, and signing out.
- **Sign-in:** every view needs a member; signed-out visitors see a
  landing page.
  - **Links from `trc open`** (see [section 5](#5-protocol)) sign a browser
    in. If the browser has no passkey for that member, the page offers to
    add one, or skip.
  - **Passkeys** (WebAuthn, `github.com/go-webauthn/webauthn`): discoverable
    credentials, so signing in needs no username; the user handle is the
    member ID, and no attestation is asked for, since the signed link
    already proves who is enrolling. Members can remove passkeys on their
    account page. Passkeys need a domain name: an instance at an IP
    address signs in with links only.
  - **Sessions** last 30 days, in an HttpOnly, SameSite=Lax cookie (with
    the `__Host-` prefix on https). Only a hash of the token is stored.
    Leaving or being removed deletes a member's sessions and passkeys.
- **Hardening:** a strict Content Security Policy (scripts, styles and
  requests from the site only, no framing), cross-site form posts refused
  (Go's `CrossOriginProtection`), HSTS on https, `no-store` on pages.

## 8. CLI

The command surface is a sketch. Each step of `trc init` is also its own
command.

| Command | Purpose | Status |
|---|---|---|
| `trc init [--import file]` | Create or import your identity; later also join, install the service and show status | identity only |
| `trc join <invite-url> [--name] [--backfill] [--no-service] [--no-open]` | Join a board (creates a key if needed), push, install the service and open the board. With a board URL and no code, reconnects an existing member's new device | done |
| `trc push [--board]` | Send changed hours to every board | done |
| `trc status` | Your identity, boards and their last push, and collected usage | done |
| `trc members` | A board's members and when each last reported | done |
| `trc leave [--board]` | Leave a board | done |
| `trc open [me \| compare <member>…] [--print]` | Open the board in your browser, signed in (or print the one-time link); a browser without a passkey offers to add one | done |
| `trc key show \| rotate \| export \| import \| send \| receive` | Key management and moving keys between machines; `rotate` tells every board | done |
| `trc service install \| uninstall \| status \| stop \| start` | Run the daemon from login: launchd agent (macOS), systemd user unit (Linux), scheduled task at logon (Windows); stop and start it, e.g. around an upgrade on Windows | done |
| `trc daemon [--log file]` | Watch, scan and push in the foreground | done |
| `trc admin invite [list \| revoke <id>]`, `trc admin remove <member>` | Owner commands (signed calls) | done |
| `trc-server init`, `run`, `owner-invite` | Create an instance, serve it, replace a lost owner invite | done |

`--board` picks a board by its name (the URL's host) or URL when you're on
several.

- **Config file:** `<trc home>/config.toml`, TOML read with our own
  parser (standard library only): `[[board]]` tables with string, integer
  and boolean values. Anything else is rejected with its line number rather
  than misread. It's written by `trc` commands; the parser is fuzzed.

## 9. Distribution

Releases are built by GoReleaser from a `v*` tag; [RELEASING.md](RELEASING.md)
has the steps and the secrets.

- **Channels:**
  - GitHub Releases: `trc` and `trc-server` archives for macOS, Linux and
    Windows, each on amd64 and arm64, named without the version
    (`trc_linux_arm64.tar.gz`) so `/releases/latest/download/…` links always
    get the newest.
  - macOS: a Homebrew cask, `brew install --cask aren55555/tap/trc`.
    Uninstalling it also removes the launchd agent, but never the identity.
  - Windows: winget (`aren55555.trc`), a Scoop bucket, and a per-user MSI
    (no administrator rights; adds trc to the user's `PATH`; removes the
    scheduled task on uninstall). Not code-signed yet, so SmartScreen warns
    on direct downloads.
  - Linux: `.deb` and `.rpm` files on each release (no hosted apt or yum
    repository yet). The packages only install the binary; `trc join`
    sets up the per-user service.
  - `trc-server`: the archives, and a multi-arch image,
    `ghcr.io/aren55555/trc-server`, on distroless (CA certificates, time
    zones, a non-root user, no shell), with its data in `/data`.
  - The invite page shows the install command for the visitor's OS first.
  - Not the Mac App Store: it requires a sandbox that can't read other
    tools' logs or install a login agent, and only distributes app bundles.
- **Signing:** macOS binaries are signed with a Developer ID certificate and
  notarized (when the Apple secrets are set). Windows binaries aren't
  signed yet.
- **Verification:** SHA-256 checksums, signed with keyless Sigstore/cosign in
  GitHub Actions; the container image is signed the same way; every file
  has a GitHub build provenance attestation.

## 10. Testing

- **Parsers:** a corpus of real transcript snippets, scrubbed of content, for
  each tool and version, with expected outputs. A `trc debug scrub` command
  lets users contribute new samples safely.
- **Unit tests:** on macOS, Linux and Windows CI runners, including the
  file-watching code for each OS.
- **Footprint check:** `TestDaemonFootprint` runs the built daemon and
  fails if it's over the idle memory and CPU budget (macOS, Linux and
  Windows).
- **Service managers:** with `TRC_SERVICE_TEST=1` (set in CI),
  `TestRealService` installs a real launchd agent, systemd user unit or
  scheduled task that runs a test helper, checks that it started, and
  removes it.
- **End-to-end:** a real `trc-server` with several `trc` clients covering
  join, push, rotation, transfer through a leaderboard, the daemon, and
  signing in to the web UI with `trc open`.
- **Web UI:** handler tests sign in with links, render every view with
  stored usage, check escaping and cross-site form posts, and register
  and use a passkey with a software authenticator (P-256, "none"
  attestation). `TestDemo` (with `TRC_WEB_DEMO=host:port`) serves a board
  of made-up usage for looking at the pages.
- **Fuzzing:** transcript parsers, the TOML parser, sign-in links, and signature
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
   Signed, grow-only hour records are already the unit peers would
   exchange; v2 still needs a method to list and fetch them.
7. **Transcript cleanup:** Claude Code deletes transcripts after
   `cleanupPeriodDays` (30 days by default). `trc` keeps its own running
   totals, so usage survives that, but only if `trc` scanned the files
   first. The daemon scans at startup and within minutes of every change,
   so this only loses usage on a machine where trc wasn't running for the
   whole cleanup period, and `trc join` on a new machine can only report
   what's still on disk.
