# Releasing Portal

A release is a `v*` tag. [release.yml](../.github/workflows/release.yml) then:

1. tests, and cross-builds `portal` for darwin/linux × arm64/amd64;
2. signs the macOS binaries with the Developer ID certificate and notarises them (if Apple credentials are set);
3. writes `SHA256SUMS` and the signed manifest (`release.json` + `.sig`);
4. builds the desktop app (universal macOS) with those same `portal` binaries inside it. It is signed and notarised if Apple credentials are set, and gets updater artifacts and `latest.json` if the updater key is set;
5. uploads everything to a **draft** release.

Check the draft, then publish it. Until it's published, nothing updates to it: `portal update`, the daemon and the app all read `releases/latest`.

```bash
git tag v0.7.0 && git push origin v0.7.0
```

## One-time setup

Only the CLI release key (1) is required. Without the updater key (2), app builds don't update themselves: testers download new versions by hand. Without Apple credentials (3), the app is only ad-hoc signed (see [Unsigned builds](#unsigned-builds)). The release job warns about each missing part and builds the rest.

Make the keys on your own machine: the private halves should only ever exist in GitHub's secrets (and an offline backup).

### 1. The CLI release key

Every installed `portal` trusts the public key compiled into it (`internal/update/key.go`). The release key goes into the GitHub repository's secrets, so the repository has to exist first (`gh repo create`). Then:

```bash
go run ./cmd/portal-release keygen        # private key → the repo's PORTAL_RELEASE_KEY secret, via gh
git add internal/update/key.go && git commit -m "Release key"
```

`keygen` hands the private key straight to `gh secret set` and never shows it. It writes the public key into the source only after `gh` has stored the private one, so a failed run changes nothing. For a different repository pass `--repo owner/name`; to also keep an offline backup, use `--stdout` and pipe it into your password manager's CLI (`--stdout | op …`), then set the GitHub secret from there.

Replacing this key (`keygen --force`) means builds already installed reject every later release, so their users have to reinstall. Do it only if the key leaks, or before the first release.

### 2. The app updater key

```bash
npx tauri signer generate -w ~/.tauri/portal.key    # asks for a password
gh secret set TAURI_SIGNING_PRIVATE_KEY < ~/.tauri/portal.key
gh secret set TAURI_SIGNING_PRIVATE_KEY_PASSWORD
gh variable set TAURI_UPDATER_PUBKEY < ~/.tauri/portal.key.pub
```

The public key goes in a repository *variable*; the release job merges it into the app's config. Dev builds have no updater config and never look for updates.

### 3. Apple

From an Apple Developer account (Team Agent or Admin):

| Secret | What |
|---|---|
| `APPLE_CERTIFICATE` | a **Developer ID Application** certificate exported as `.p12`, base64: `base64 -i cert.p12 \| gh secret set APPLE_CERTIFICATE` |
| `APPLE_CERTIFICATE_PASSWORD` | the `.p12`'s export password |
| `APPLE_ID` | the Apple ID email used to notarise |
| `APPLE_PASSWORD` | an [app-specific password](https://account.apple.com) for that Apple ID |
| `APPLE_TEAM_ID` | the 10-character team ID |

### Unsigned builds

Until Apple credentials are set, `Portal.app` is ad-hoc signed and not notarised. A copy downloaded in a browser is quarantined, so macOS refuses to open it the first time. Testers clear that once:

```bash
xattr -dr com.apple.quarantine /Applications/Portal.app
```

or open it, then go to System Settings → Privacy & Security → **Open Anyway**. `install.sh` downloads with curl, which doesn't quarantine, so the CLI is unaffected. App updates install without the prompt, because the updater's download isn't quarantined either.

## What users verify

- **`portal update` and the daemon** fetch `release.json` and its signature, check it against the compiled-in key, refuse anything not newer than what's running, download their platform's binary, check its SHA-256 against the signed manifest, and swap it in atomically. A tampered binary, a forged or edited manifest, or a replayed old release is refused (`internal/update` tests).
- **The daemon** only updates itself when it runs as a service (`portal daemon install`), is a release build, and can write its own binary. After installing, it exits and launchd/systemd start the new one. `portal update --auto off` turns it off.
- **The app** uses Tauri's updater, which checks the bundle against the updater key; the tray offers "Update to X…", and so does the window (Settings → Updates). It checks when it starts, every six hours by the clock (so a Mac that slept checks soon after it wakes), one minute after a failed check (then 5, 15 and 60), and on **Check now**. It never installs without a click, and looks at `latest.json` again right before it does: the download address is the same for every release, so an older signature wouldn't match. The `portal` inside the app is part of that bundle: it never replaces itself (`portal update` says so), and after an update the app restarts the daemon it started on the new binary.
- **`install.sh`** checks `SHA256SUMS` from the same release. That catches broken downloads, not a compromised host: from then on, updates are signature-checked.
