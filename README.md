# Portal

**Your dev environment, on every machine.**

Portal keeps env files and secrets, and the agent config that lives in a project (`.mcp.json`, `.claude/settings.local.json`), in sync across every machine your agents run on (laptops, VPSs, CI runners) and across teammates. It's as easy as Tailscale and end-to-end encrypted.

- Product and architecture: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- Design system (v2 "Vision"): [docs/DESIGN.md](docs/DESIGN.md)
- What's left out for now, and what has to happen before a public launch: [docs/ROADMAP.md](docs/ROADMAP.md)

Status: **private alpha.** Testers start with [docs/ALPHA.md](docs/ALPHA.md). Syncing env files across machines (CLI, background daemon, macOS app), pairing, conflicts, revoking a lost machine, a recovery kit and signed updates all work. **Nobody outside the project has reviewed its cryptography yet**, so keep another copy of anything you can't afford to lose or leak. Agents can use secrets through MCP without seeing them, and you choose which machines read which projects.

## Install

**Mac:** download `Portal_*.dmg` from [Releases](https://github.com/1450Digital/portal/releases), drag Portal to Applications and open it. The app carries the `portal` CLI and links it at `~/.local/bin/portal`. It makes your account (or joins the one you have), gives you your recovery kit, and starts Portal in the background, with no terminal.

**Linux, servers, or the CLI alone:**

```bash
curl -fsSL https://github.com/1450Digital/portal/releases/latest/download/install.sh | sh
```

Alpha builds may not be signed by Apple yet. If macOS says it can't check Portal for malicious software, run `xattr -dr com.apple.quarantine /Applications/Portal.app` once (or System Settings → Privacy & Security → Open Anyway).

## Layout

```
cmd/portal/     CLI + daemon + relay entrypoint (one Go binary)
internal/       Go packages: crypto, engine, daemon, relay, cli, update, …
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
make app-dev    # desktop app with hot reload (its build compiles the CLI it carries, so it needs Go too)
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

Day to day: `portal status`, `portal push`, `portal pull` (merges `.env` key by key), `portal resolve .env`. When two machines change the same key, only that key waits for `portal resolve`: it keeps each machine's value meanwhile, and the rest of the file goes on syncing. `portal resolve .env --each` lets each machine keep its own.

Some values belong to one machine: a port, a local database URL, your own API key on your laptop. `portal keep PORT` (or `portal keep PORT=3001`) makes the key this machine's own: other machines' changes leave it alone, and edits to it here stay here. `portal keep` lists who keeps what, and `portal unkeep PORT` goes back to the shared value. `portal log` shows recent changes by key name, and `portal undo` takes back the last change this machine sent, keeping everything changed since.

A laptop sends its edits as soon as you save. A server or agent box joined with `--follower` (the default from `install.sh`) receives every change but keeps its own edits until you run `portal push` there; so do the worktrees and clones the daemon fills in. Which machines follow is part of each project's rules, set from a machine that sends: `portal device role vps follower` on the laptop, or **sends / follows** in the app's machine dialog. A follower can't make itself a source again, and projects it gets later make it a follower too. `portal access settle laptop` lets only chosen machines settle conflicts with their own value. `portal init` in a filled-in checkout makes it send. Something off? `portal doctor` checks the install, keystore, relay, account and daemon, says what to fix, and prints a report with no secret values that you can paste into a bug report.

Or let the daemon do it:

```bash
portal daemon install        # launchd on macOS, systemd on Linux; syncs live, fills new worktrees
portal daemon status
eval "$(portal hook zsh)"    # in ~/.zshrc: flags conflicts when you cd into a project
```

## Who can read what

Every machine you approve gets every project, and every new one, unless you choose otherwise. For a server or an agent box, give it only what it needs:

```bash
portal approve 7-guitar-ocean --only acme/api   # just this project, and none of the new ones
portal device new-projects old-vps off          # an approved machine stops getting new projects
portal access                                   # in a project: which machines can read it
portal access add vps                           # give it this project, history included
portal access remove vps                        # it sees nothing written from now on
portal delete                                   # no machine syncs it any more
```

`portal device ls` shows which machines get new projects. Files on disk are never touched by `access` or `delete`. `delete` stops the syncing; the project's encrypted history stays on the relay.

## Share a project with your team

Your edits always reach your own machines. They reach your team when you share them.

```bash
portal team invite --role writer     # in the project: shows a code for your teammate
portal team accept 5-maple-river --relay https://…   # on their machine (makes them an account if they have none)
portal share                         # send your edits to the team (or: portal share PORT)
portal team                          # who's in, and their roles
portal team role sara reader         # readers receive but don't share; admins also manage the team
portal team remove sara              # new key; Portal lists what she could read
```

A teammate reads the project from the day they join, never its history or your machines' own values. In the app, the People tab invites (it shows the code and the command to send), changes roles and removes people, and the Teams screen lists everyone you share with. The owner and the admins they choose manage who is in a project.

To give people several projects at once, make a team. Invite someone once and they get every project it has, and the ones you give it later:

```bash
portal teams create Design
portal teams give Design --env staging     # in a project: development and staging, nothing else
portal teams invite Design                 # shows a code; they run portal team accept, as above
portal teams remove Design sara            # out of all of it, with new keys
```

In the app this is the Teams screen. `--env` is a real limit: the team's people never get the other environments' keys. Development is always included, since it holds the project itself.

If a teammate changed a key for the team while you had your own value, `portal share` holds that key back and asks which wins: `portal share --mine PORT` or `--theirs PORT` (buttons in the app). A key a machine keeps for itself gets a notice instead, and stays.

```bash
portal team ask                      # in a clone of a project you're not in: asks your teammates for it
portal team requests                 # those who run a project see who's asking
portal team approve sara --role reader   # or: portal team decline sara
```

**CI runners and agent boxes** join as service machines, readers the team owns with no secrets on their disk:

```bash
portal team invite --service                                   # in the project
portal team accept 5-maple-river --relay https://… --yes       # on the runner, which gets an account of its own
portal run -- npm test                                         # in its clone: secrets set for that command only
```

Remove one like a person: the project moves to a new key.

## Environments: production values on main

One project can hold production, staging and development values. Each checkout gets the environment its branch maps to, and development otherwise:

```bash
portal env add production        # starts as a copy of development; offers to map your default branch
portal env map 'release/*' staging
portal env                       # the environments, the branch rules, and which one this checkout has
portal env use staging           # keep this checkout on staging, whatever its branch (--branch to undo)
portal run --env production -- npm run migrate   # another environment's values, read from the vault
```

When a checkout's branch changes, the daemon rewrites its files with that environment's values, once git is idle and never over edits you haven't sent.

On a team project, everyone reads an environment unless it's restricted:

```bash
portal env add production --restricted   # the owner, the admins, and those you grant
portal env grant production sara --role reader
portal env revoke production sara        # a new key she doesn't get
portal access add deploy-box --env production
portal team invite --service --env production   # a deploy box that only ever runs with production values
portal env edit production               # change production's .env without switching branch
```

In the app, the project page has the same: an environment switcher above the tabs, the branch rules under it, who reads each environment in its People tab, and each checkout's branch and environment, which you can pin.

A tool that reads another file, or a package of a monorepo, can get the same values written again elsewhere. A mirror is written, never read, and only where git ignores it:

```bash
portal env mirror .env .env.local
portal env mirror .env apps/web/.env --keys 'NEXT_PUBLIC_*'
```

## Agents: use secrets without seeing them

Give an agent a session instead of the values. It can list the keys and run commands with them set, and their values are masked in what it reads back. It can read a value only if you allow that key.

```bash
portal session new --name claude --reveal PUBLIC_URL --ttl 8h   # in a project: prints a token, once
claude mcp add portal -e PORTAL_SESSION=pst_… -- portal mcp     # or any MCP client: `portal mcp` over stdio
portal session log claude                                       # every list, run, reveal and refusal
portal session revoke claude                                    # its next call is refused
```

This keeps secrets out of the model's context, and so out of transcripts and the model provider's logs. It isn't a sandbox: anything running as you can read what you can.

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

The app is a window and a tray over the daemon: Fleet (projects × machines sync map), each project's files and key names (values masked), approving a `portal join`, removing a machine, resolving conflicts, and importing the env files already on your machine.

The packaged app carries the `portal` CLI (`Portal.app/Contents/MacOS/portal`) and links it at `~/.local/bin/portal` unless a `portal` is already there. On first run it makes an account or joins one with a code, shows the recovery kit once, then runs `portal daemon install` with its own CLI. Accepting a team invite with no account yet, and `portal recover`, are still for the terminal. That CLI updates with the app, not by itself. After an app update, the app restarts the daemon on the new binary.

```bash
portal daemon install          # the app shows what the daemon sees
cd app && npm run tauri dev    # or: npm run dev, then open http://localhost:1420 (proxied to the daemon)
```

## Relay

Run a local relay (stores only ciphertext; open registration, loopback only):

```bash
./bin/portal relay --dev
```

Self-host: set `PORTAL_RELAY_REGISTRATION_TOKEN`, run `portal relay --addr :8740`, and put it behind TLS (with `--trust-proxy` if only the proxy can reach it). [deploy/relay](deploy/relay/README.md) does both with Docker and Caddy, and backs the database up every 6 hours (`--backup-dir`). The wire format and relay API are specified in [docs/PROTOCOL.md](docs/PROTOCOL.md).

## Releasing

Push a `v*` tag; [.github/workflows/release.yml](.github/workflows/release.yml) builds, signs (once Apple credentials are set), notarises and drafts the release. One-time setup is in [docs/RELEASING.md](docs/RELEASING.md).
