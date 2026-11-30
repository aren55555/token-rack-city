# Releasing

Pushing a `v*` tag runs `.github/workflows/release.yml`, which uses
GoReleaser (`.goreleaser.yaml`) to publish:

| What | Where |
|---|---|
| `trc` and `trc-server` archives for macOS, Linux and Windows (amd64, arm64) | the GitHub release |
| `trc_<arch>.deb`, `trc_<uname -m>.rpm` | the GitHub release |
| `trc_amd64.msi`, `trc_arm64.msi` (per-user Windows installer, unsigned) | the GitHub release, from the `msi` job |
| `checksums.txt`, signed with Sigstore (`checksums.txt.sigstore.json`) | the GitHub release |
| Build provenance attestations for every file | GitHub (`gh attestation verify`) |
| Homebrew cask `trc` | [aren55555/homebrew-tap](https://github.com/aren55555/homebrew-tap) `Casks/` |
| Scoop manifest | aren55555/scoop-bucket `bucket/` |
| winget manifest `aren55555.trc` | a pull request to microsoft/winget-pkgs, from aren55555/winget-pkgs |
| `ghcr.io/aren55555/trc-server` (linux/amd64, linux/arm64), signed with Sigstore | GitHub Container Registry |

The macOS binaries are signed with a Developer ID certificate and
notarized when the Apple secrets are set.

## One-time setup

1. **Make this repository public.** Homebrew, Scoop and winget download
   release files without credentials.
2. **Create `aren55555/scoop-bucket`**, a public repository with a README.
   Users add it with `scoop bucket add aren55555 https://github.com/aren55555/scoop-bucket`.
3. **Fork [microsoft/winget-pkgs](https://github.com/microsoft/winget-pkgs)**
   to `aren55555/winget-pkgs`.
4. **Add repository secrets** (Settings → Secrets and variables → Actions):

   | Secret | What |
   |---|---|
   | `PACKAGES_GITHUB_TOKEN` | A classic personal access token with the `public_repo` scope. It pushes to homebrew-tap, scoop-bucket and the winget-pkgs fork, and opens the winget pull request. (A fine-grained token can't open pull requests on microsoft/winget-pkgs.) |
   | `MACOS_SIGN_P12` | Your "Developer ID Application" certificate and private key, exported from Keychain Access as a .p12, then base64-encoded: `base64 -i cert.p12 \| pbcopy` |
   | `MACOS_SIGN_PASSWORD` | The .p12's password |
   | `MACOS_NOTARY_ISSUER_ID` | App Store Connect → Users and Access → Integrations → App Store Connect API: the issuer ID |
   | `MACOS_NOTARY_KEY_ID` | The ID of an API key there with the Developer role |
   | `MACOS_NOTARY_KEY` | That key's .p8 file, base64-encoded: `base64 -i AuthKey_XXXX.p8 \| pbcopy` |

   Without the Apple secrets, releases still work, but direct downloads of
   the macOS binaries need a security override, and the Homebrew cask's
   binary is quarantined.

5. **After the first release**, make the container package public: GitHub
   profile → Packages → trc-server → Package settings → Change visibility.

## Dry run

Actions → release → Run workflow builds everything as a snapshot, including
the container image and both MSIs (installed and uninstalled on the Windows
runner as a test), and publishes nothing. The files are kept as workflow
artifacts for two weeks.

Locally (without the image or signing):

```console
mise exec goreleaser@latest -- goreleaser release --snapshot --clean --skip=docker,sign
```

## Cutting a release

```console
git tag -a v0.1.0 -m "v0.1.0"
git push origin v0.1.0
```

Then:

- Check the release page, the cask in homebrew-tap and the Scoop manifest.
- The winget pull request waits for Microsoft's automated checks and a
  moderator; the first submission of a new package takes longest.
- Tags with a pre-release suffix (`v0.2.0-rc.1`) publish a GitHub
  pre-release and skip winget, and the image isn't tagged `latest`.

## Upgrades and the background service

- **macOS and Linux:** the daemon notices within a minute that its
  executable was replaced and restarts itself, in the same process, with
  the new version.
- **Windows:** a running program's file can't be replaced. The MSI stops
  the scheduled task before installing and starts it again after. With
  Scoop or winget, run `trc service stop` before upgrading and
  `trc service start` after (or log out and in).
