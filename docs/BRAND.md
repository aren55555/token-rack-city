# Brand

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="brand/logo-night.svg">
  <img src="brand/logo-day.svg" alt="token-rack-city" width="480">
</picture>

token-rack-city counts tokens like money. The name nods to Tyga's "Rack
City" (a rack is a thousand dollars), and the nod stays subtle:

- The name, the logo and the "racks" unit carry it.
- No lyrics, no artist name or likeness, no cover art.
- Never "Rack City" on its own: always token-rack-city (or `trc`).
- Menus, settings, errors and help stay in plain words.

## The mark: the Brick

A banded stack of bills seen from above at an angle: greenback green with a
paper band. It's the favicon, the app icon and the README's logo. On its own
tile (`#14112a`) it works in any setting; without one it switches between
its night and day colors.

In the terminal it's three characters wide, in `trc status` and `trc join`:

```
▄▄▄▄▄▄  token-rack-city
██▓▓██  trc v0.1.0 (go1.27.4, darwin/arm64)
```

## The wordmark: Tube

"TOKEN RACK CITY" in Monoton, a neon-tube face by Vernon Adams (SIL Open
Font License, `tools/brand/OFL.txt`). The files hold its outlines, so no
page needs the font. At night it's pale pink (`#ffd6f6`) with a pink glow
(`#ff4fd8`); by day it's `#c4128f` with no glow. Keep it large enough for
its lines to read: 22 px tall at the least.

## Colors: Greenback Night

| | Night | Day |
|---|---|---|
| Ground | `#0b0918` | `#f3f0fa` |
| Panel | `#14112a` | `#fbf9ff` |
| Ink | `#f2eeff` | `#120f24` |
| Greenback (links, current tab, buttons, focus) | `#2bd67b` | `#0d8a4a` |
| Gold (rank 1, Mayor) | `#f2c230` | `#a87800` |
| Neon pink (the wordmark's glow, Night Shift) | `#ff4fd8` | `#c4128f` |
| Banknote (the Brick's band) | `#efe6c8` | `#efe6c8` |

Brand colors are for the chrome. Charts keep their own eight series colors,
validated for colorblind separation (`server/internal/web/static/style.css`).
Text on the panel meets 4.5:1; badge text uses deeper day steps to do so.

## Words

- **Racks:** token counts are shown in racks, a million tokens each. The
  footer of every page says so.
- **Badges** on the leaderboard, one member each per period: Mayor (most
  tokens), Big Spender (highest estimated cost), Cache Money (biggest share
  of input read from the cache), Night Shift (most tokens between midnight
  and 5 am) and New in Town (joined this week).

## Files

`tools/brand` draws every logo file and icon from one definition. After
changing it, run `mise run brand` (or `go run ./tools/brand`) and commit
the results; CI checks they match. Run it on an arm64 machine (Apple
silicon): the SVGs are the same everywhere, but the rasterized PNG, ICO and
`.syso` bytes differ slightly on amd64, and CI checks on arm64.

| File | Use |
|---|---|
| `docs/brand/logo-night.svg`, `logo-day.svg` | README and docs |
| `docs/brand/social.png` | GitHub's social preview (Settings → General → Social preview) |
| `server/internal/web/static/mark.svg`, `wordmark.svg`, `favicon.svg` | the web app |
| `packaging/windows/trc.ico` | the MSI's icon in Installed apps |
| `client/cmd/trc/rsrc_windows_*.syso` | `trc.exe`'s and `trcw.exe`'s icon |
