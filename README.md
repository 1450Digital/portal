# Portal

**Your dev environment, on every machine.**

Portal keeps env files, secrets and agent config in sync across every machine your agents run on (laptops, VPSs, CI runners) and across teammates. It's as easy as Tailscale and end-to-end encrypted.

- Product and architecture: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- Design system (v2 "Vision"): [docs/DESIGN.md](docs/DESIGN.md)

Status: **M0, foundation.** Nothing syncs yet.

## Layout

```
cmd/portal/     CLI + daemon + relay entrypoint (one Go binary)
internal/       Go packages (cli, version; crypto, sync, … land per milestone)
ui/             @portal/ui: v2 design tokens + React components
app/            Tauri v2 desktop app (tray + window)
docs/           architecture and design
```

## Develop

Requirements: Go 1.27+, Rust stable (via rustup), Node 24+.

```bash
make            # lint + test + build → bin/portal
make cross      # static binaries for darwin/linux × arm64/amd64 → dist/
npm install     # JS workspaces (ui, app)
make app-dev    # desktop app with hot reload
```

## Try it

```bash
./bin/portal relay --dev                          # terminal 1: a local relay

cd ~/code/your-repo                               # terminal 2: your laptop
portal login --relay http://127.0.0.1:8740
portal init                                       # finds untracked .env files

# another machine (or another PORTAL_HOME on this one):
portal join --relay http://127.0.0.1:8740 --inject-only    # shows a code like 7-guitar-ocean
# back on the laptop:
portal approve 7-guitar-ocean

portal run -- claude                              # on the new machine: secrets injected, nothing on disk
```

Leave out `--inject-only` to get files on disk instead (`portal pull`). A fresh server can install and join in one line:

```bash
curl -fsSL <release-url>/install.sh | sh -s -- --relay https://relay.example.com --inject-only
```

Day to day: `portal status`, `portal push`, `portal pull` (merges `.env` key by key), `portal resolve .env`. Something off? `portal doctor` checks the install, keystore, relay, account and daemon, says what to fix, and prints a report with no secret values that you can paste into a bug report.

Or let the daemon do it:

```bash
portal daemon install        # launchd on macOS, systemd on Linux; syncs live, fills new worktrees
portal daemon status
eval "$(portal hook zsh)"    # in ~/.zshrc: flags conflicts when you cd into a project
```

## When a machine is lost

```bash
portal device revoke old-vps   # locks it out, moves every project to a new key,
                               # and lists the secrets it could read: change those at their source
```

The app does the same from Fleet (hover a machine, then the remove icon).

Signing up prints a **recovery kit**: an account id and a key to keep offline (print it, or put it in a password manager). If every machine is gone:

```bash
portal recover --relay https://relay.example.com   # asks for the account and key on the kit
portal device revoke <each lost machine>
portal recovery-kit new                            # the used kit is retired
```

## Updates

```bash
portal update            # installs the newest release, only if it's signed with Portal's release key
portal update --check
portal update --auto off # the daemon (as a service) otherwise updates itself every 6 hours
```

## Desktop app

The app is a window and a tray over the daemon: Fleet (projects × machines sync map), each project's files and key names (values masked), approving a `portal join`, resolving conflicts, and importing the env files already on your machine.

```bash
portal daemon install          # the app shows what the daemon sees
cd app && npm run tauri dev    # or: npm run dev, then open http://localhost:1420 (proxied to the daemon)
```

## Relay

Run a local relay (stores only ciphertext; open registration, loopback only):

```bash
./bin/portal relay --dev
```

Self-host: set `PORTAL_RELAY_REGISTRATION_TOKEN`, run `portal relay --addr :8740`, and put it behind TLS. [deploy/relay](deploy/relay/README.md) does both with Docker and Caddy. The wire format and relay API are specified in [docs/PROTOCOL.md](docs/PROTOCOL.md).

## Releasing

Push a `v*` tag; [.github/workflows/release.yml](.github/workflows/release.yml) builds, signs, notarises and drafts the release. One-time setup is in [docs/RELEASING.md](docs/RELEASING.md).
