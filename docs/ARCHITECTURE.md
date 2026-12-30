# Portal — Architecture

Status: private alpha, with no outside security review yet. What is left out or put off, and why: [ROADMAP.md](ROADMAP.md). Design: [DESIGN.md](DESIGN.md).

**Portal keeps a builder's dev environment (secrets, env files, the agent config in each project) identical across every machine their agents run on, and across teammates, with Tailscale-level ease and end-to-end encryption.**

---

## 1. Principles

1. **The server never sees plaintext.** It stores and relays ciphertext. A compromised relay can withhold data but cannot read it or add a device.
2. **Machines are first-class.** The core model is *machines × projects*. A project can have environments (E1), but nobody switches between them by hand: a checkout's git branch picks its environment, and each machine reads only the environments it's given.
3. **One binary.** `portal` is the CLI, the daemon (`portal daemon`) and the relay (`portal relay`, for self-hosting).
4. **CLI and GUI are equal clients of the daemon** through a LocalAPI. Neither holds state of its own.
5. **Outbound only.** Every machine makes outbound HTTPS/WebSocket connections to the relay. No peer-to-peer, no open ports, works behind any NAT.

---

## 2. Components

```
 ┌──────────── machine (laptop / VPS) ─────────────┐
 │  portal CLI ─┐                                  │
 │  Desktop app ┼─ LocalAPI (unix socket / pipe) ─ portal daemon ── fs watcher, git detector,
 │  shell hook ─┘                                  │   keystore, local SQLite, crypto
 └──────────────────────────────────────┬──────────┘
                                         │ HTTPS + WebSocket (ciphertext only)
                                ┌────────▼────────┐
                                │  portal relay    │  signed requests, device registry,
                                │  SQLite          │  per-vault append-only log, push
                                └──────────────────┘
```

| Component | Tech |
|---|---|
| CLI + daemon + relay | Go (single module), `cobra` CLI, polling watcher (no fsnotify; see §7), `zalando/go-keyring` (file fallback on headless Linux) |
| Crypto | `crypto/ed25519`, `golang.org/x/crypto` (X25519, XChaCha20-Poly1305, HKDF); CPace over ristretto255 for pairing (`filippo.io/cpace`; see PROTOCOL §8) |
| Local state | SQLite (`modernc.org/sqlite`, no cgo, so cross-compiling stays trivial) |
| Relay storage | SQLite on local disk (`modernc.org/sqlite`), hosted and self-hosted alike; backups copied to S3-compatible storage. Postgres waits until one server isn't enough ([ROADMAP.md](ROADMAP.md)) |
| Realtime | WebSocket (`coder/websocket`) for push; clients pull by sequence number |
| Desktop app | Tauri v2 (thin Rust shell, tray/menu bar) + React + TypeScript + Vite |
| Shared UI | `ui/` package: tokens from DESIGN.md as CSS variables, components, bundled fonts (Inter, Archivo Narrow, Geist Mono, all OFL) |
| Distribution | `curl \| sh` installer (checksummed); Developer ID signed, notarised macOS binaries and app; an ed25519-signed release manifest that `portal update` and the daemon verify before installing (`internal/update`); the Tauri updater for the app; the relay as a Docker image behind Caddy (`deploy/relay`). Later: Homebrew tap, `.deb`/`.rpm` |

---

## 3. Repository layout

```
portal/
  cmd/portal/            main.go: CLI, daemon, relay subcommands
  internal/
    crypto/              keys, sealing, signed device chain, test vectors
    keystore/            OS keychain + file fallback
    vault/               vault keys, membership, rotation
    envfile/             .env parser/writer that round-trips (order, comments, quotes) + key-level 3-way merge
    engine/              client core: login, chain trust, vault views, pull/push/merge/resolve
    home/                per-machine state dir ($PORTAL_HOME): config, encrypted log cache, checkouts
    project/             git remote normalisation, project identity, worktree detection
    daemon/              sync loop, worktree/clone fill, LocalAPI (status, app model, actions), launchd/systemd service, shell hook
    pairing/             pairing codes, CPace handshake, encrypted request/reply
    relay/               server: auth, device registry, vault log, push
    inject/              `portal run`: env injection into a child process
    update/              signed release manifests; verify and install new binaries
  cmd/portal-release/    maintainer tool: make the release key, sign a release
  deploy/relay/          Dockerfile, compose file and Caddyfile for hosting a relay
  app/                   Tauri desktop app (src-tauri + React)
  ui/                    shared React components + tokens
  docs/                  ARCHITECTURE.md, DESIGN.md, PROTOCOL.md (M1)
  scripts/install.sh
```

---

## 4. Identity and crypto

- **Account:** made on its first device, with no password: the account *is* its device chain, and its ID comes from the chain's first entry. The relay asks for a registration token or a teammate's invite to make one. Neither gives any decryption.
- **Device:** on first run, each device generates an **Ed25519** key pair (signing) and an **X25519** key pair (encryption). Private keys live in the OS keystore.
- **Device chain:** the account's device list is an append-only chain of signed statements ("device B added by device A"). Clients verify the whole chain, so the relay cannot inject a device.
- **Vault (= one project):** a random 256-bit vault key, wrapped (sealed) to every authorised device's X25519 key. File versions are encrypted with XChaCha20-Poly1305 under that key, with project id + file path + version as associated data.
- **Revocation:** removing a device rotates every vault key; the rotate entry carries the new key's grants, so the rotation is one atomic log append, and any machine holding a vault heals it if the revoker couldn't. Current versions are not re-encrypted (the revoked device already read them). The CLI and app then list, per project, the keys it could read, so you rotate the real secrets at their source.
- **Recovery kit:** a printable key, made at signup, from which a paper device's keys are derived. It sits on the chain and holds every vault, so it can approve a new machine when all others are lost (`portal recover`). A new kit revokes the old one. See PROTOCOL §3.1.

## 5. Pairing (`portal join`)

1. New machine: `portal join` generates device keys, opens a pairing session on the relay, and prints a code (`7-guitar-ocean`). The number is a public slot; the two words are the secret.
2. Trusted machine: `portal approve 7-guitar-ocean` (later also the app). Both sides run a CPace PAKE over the words through the relay; a wrong word fails before anything is revealed, and the relay can't test guesses offline.
3. The approver then sees the new machine's name, OS, hostname and mode (authenticated by the words) and the relay-reported IP, and confirms.
4. The approver signs "add device" onto the chain and grants every vault key, then sends the account ID under the PAKE key. The new machine pins it and verifies it is on the signed chain.
5. Mode per machine: **files on disk** (`pull` writes `.env` files) or **inject-only** (`portal run` only; `pull`/`resolve` refuse). Inject-only is the default advice for agent boxes. After joining, `portal daemon install` keeps it in sync.

`scripts/install.sh` downloads the binary, checks it against `SHA256SUMS`, and passes any arguments to `portal join`, so a fresh VPS is one line: `curl -fsSL …/install.sh | sh -s -- --relay … --inject-only`. It joins as a follower unless `--source` is passed.

## 6. Sync model

- Each vault has an **append-only log** on the relay. Entries are `{seq, file_path, base_version, ciphertext, author_device, signature}`.
- A write includes its `base_version`. If the head moved, the client fetches and merges:
  - `.env` files: **key-level three-way merge**. Non-overlapping changes auto-merge. A key edited on one side and deleted on the other keeps the edit. A key both sides changed differently is **held**: it keeps each machine's own value and is left out of what that machine pushes, while the rest of the file goes on syncing, until `portal resolve` picks a side ([SYNC-RULES.md](SYNC-RULES.md) R3, R5).
  - Other files: a change on both sides is a conflict on the whole file. A follower never stops on one: it takes the new version and sets its own copy aside in `$PORTAL_HOME/set-aside`.
- **Who sends** ([SYNC-RULES.md](SYNC-RULES.md) R1, R2): the daemon pushes edits by itself only on a *source* machine, in a checkout you added (`portal init`, `portal add`, an import in the app). A *follower* (`portal join --follower`, the default from `install.sh`; `portal device role`) and the worktrees and clones the daemon fills in receive every change but keep their own edits until `portal push`.
- **Project rules** ([SYNC-RULES.md](SYNC-RULES.md) §4.8, A1): who follows and who may settle conflicts with their own value are a signed file in each project's vault (`.portal/policy.json`), set from any machine that sends and replayed the same way by every machine. A version written by a follower counts only if it makes its author a follower; anything else is ignored everywhere, so a VPS can't make itself a source or change who reads the project.
- **Teams** ([SYNC-RULES.md](SYNC-RULES.md) §4, T1; [PROTOCOL.md](PROTOCOL.md) §5.7, §8.3): a project belongs to the account that put it on Portal, and its owner can share it with other accounts as writers or readers. The member list is a signed file in the vault (`.portal/members.json`) that only the owner's machines write; every machine verifies teammates' entries against their own device chains, fetched from the relay and checked from their account IDs. Each account syncs a team project through its own copy (a personal vault only its machines read), so edits reach its machines at once and the team on `portal share`. A new member reads from a fresh key onwards, never the history; removing one moves the project to a key their machines don't get. Since T2 the owner can make members admins, who run the team too (only the owner changes who the admins are, enforced by every client from the signed member list); service machines join as team-owned inject-only readers; and accounts that share a project can ask each other for others through a signed, sealed relay inbox (PROTOCOL §8.4). Since T3 a *team* (SYNC-RULES §4.11, PROTOCOL §5.9) is a named list of people with a vault of its own, given projects by those who run them, whole or limited to chosen environments; the machines that run a project bring its member list and keys in line with its teams at every sync.
- **Machine values** ([SYNC-RULES.md](SYNC-RULES.md) R4, built in S2): `portal keep PORT` makes a key this machine's own. It keeps its value here, other machines' changes leave it alone, and edits to it here stay here. A machine's own values for a file live in the project's vault at `.portal/machine/<device id>/<path>`, written only by that machine (readers ignore a layer any other device wrote), so the project's access list and key rotation cover them and its other checkouts and new worktrees get them. On disk there is one file, the shared version with this machine's values rendered in; what is pushed is that file with them taken out. "Each machine keeps its own" is the third way to settle a held key, and the suggested one for host-like keys (ports, hosts, URLs to localhost). A follower whose edited key changes elsewhere keeps its value as its own rather than holding it.
- **Undo** (R6): any version of a file can be taken back, keeping every later change (`portal undo`, Undo on a row of the app's history). For an env file the change is reverted key by key; if a key it changed has changed again since, nothing is written. The undo is a new version, so undoing it redoes.
- History is kept for good: every version stays on the relay, encrypted. Nothing prunes it, and `portal delete` only marks a project deleted ([ROADMAP.md](ROADMAP.md)).

## 7. Project identity and worktrees

- Project id = normalised git remote (`github.com/acme/storefront-api`) + optional subpath.
- The daemon finds new checkouts of known projects: worktrees of every known checkout (`git worktree list`, every 2 s), and clones next to known checkouts or under configured `roots` (every 30 s). A new checkout gets only the files git ignores there; anything else is reported, not written.
- It watches by polling (tracked files every second, pushed once their content has been stable for a tick). That's cheaper than a watcher dependency for a handful of small files, and it works on network filesystems.
- Changes from other machines arrive live over the relay's event stream; a full sync every minute is the fallback.
- CLI commands and the daemon share one lock per machine (`$PORTAL_HOME/lock`), so they never interleave.
- The daemon serves its state on a LocalAPI: HTTP over a unix socket (0600, in a 0700 directory) that carries status, never secrets. `portal daemon status`, the shell hook and the desktop app all use it. Every request that changes something must carry a `Portal-Client` header, and requests with an `Origin` but no such header are refused, so a web page can't drive it even through a dev proxy.

  | Endpoint | What |
  |---|---|
  | `GET /v1/status` | machine, relay, checkouts and their file states, recent activity |
  | `GET /v1/model` | what the app shows, rebuilt each sync: machines, projects (files, key names with masked values, history), the sync map from head receipts, conflicts |
  | `POST /v1/sync` | sync now |
  | `GET /v1/conflict?root&path`, `POST /v1/resolve` | a conflict with masked values and what merged on its own; pick a side per key |
  | `POST /v1/pairings`, `POST /v1/pairings/{id}` | approve a `portal join` from the app: the code first (returns the authenticated request), then the decision (projects, mode) |
  | `GET /v1/import`, `POST /v1/import` | onboarding: env files in git checkouts under `~/code`, `~/dev` and friends plus `roots`, and putting the chosen ones on Portal |
  | `GET /v1/settings`, `POST /v1/settings`, `POST /v1/update`, `POST /v1/roots/remove` | the Settings screen: this machine (mode, role, new projects, keystore), the account and recovery kit, the version and automatic updates (check, and install when the daemon runs as a service and owns its binary), the service and when the shell hook last asked, watched folders. When the daemon came with the app, the app's updater installs and this only says what is out: the window shows both, and why when they disagree (`app/src/updates.ts`). Changes are written over the config on disk as it is, so the CLI's meanwhile stay. `GET` answers from the last sync and the changes made since: it asks the relay nothing and doesn't wait for the sync loop |
  | `POST /v1/envs` | a project's environments (SYNC-RULES §4.10): add, remove, map and unmap a branch, restrict and open, grant and revoke, and pin a checkout (`use`). The model has each project's environments, each with its own view |
  | `POST /v1/teams` | teams (SYNC-RULES §4.11): create, rename, delete, remove someone, change their role, give and take a project, let someone back in. Answers with what moved to a new key, the keys people could read, and what isn't done yet. The model has each team with its people, projects and pending work |
  | `POST /v1/joins`, `POST /v1/joins/{id}` | join with a code from the app, a team or a project: the code first (returns who invites and to what), then the answer |

  Values are masked before they leave the daemon: URLs keep everything but their password (and token-like usernames and query strings), long values keep four characters at each end, short ones show nothing. In a conflict, a port (`PORT`, `*_PORT`) and a host that is `localhost` or an IP address are shown whole: they're config, and as dots both sides look the same. To compare any other value, `portal resolve <file> --show` prints both in the terminal.

  **Before there is a daemon** (it runs only once the machine is on an account), the packaged app signs in with the CLI it carries: `portal login`, `join` and `recovery-kit new` take `--json` and answer in JSON lines. The registration token goes in the environment, never an argument. The recovery kit passes once through the window and is written nowhere; if the app closes before the person says they saved it, the next start offers a new kit, which retires the first.
- The desktop app holds no state. Its Rust side has one command, `daemon(method, path, body)`, a small HTTP/1.0 client over the same socket (it finds it the way the CLI does: `$PORTAL_HOME`, else `~/.config/portal`). The tray polls status every 3 s and rebuilds its menu only when what it shows changes. Under `vite dev` in a plain browser, `/localapi/*` is proxied to the socket so the screens can be checked against a real daemon. Screens that ask every few seconds wait for each answer before the next question (`app/src/poll.ts`). Screens: Fleet, Activity, Agent access, Teams, Settings, and each project (with its environments); machines are added, given projects and removed from the app.
- The shell hook (`eval "$(portal hook zsh)"`) asks the daemon when you `cd` into a repo and prints a line only when something needs you (a conflict, a file it didn't write, a relay warning).
- Offline, machines work from their verified cache (device chain, grants and log, all still encrypted): `status` and `run` keep working, and pushes wait.

## 8. Agent modes

| Mode | How | What Portal can log |
|---|---|---|
| **Injected** (v1) | `portal run -- claude` decrypts in memory and execs the child process with the env set. Nothing is written to disk. | Session start/stop and which secrets were in scope |
| **Brokered** (M8) | `portal session new` scopes a token to one project's keys; the agent's MCP client runs `portal mcp` with it. Tools: `list_secrets` (names), `run_with_secrets` (runs a command with them set, values masked in its output), `get_secret` (only keys the session may reveal). `portal get` follows the same rules under a session. | Every list, run (keys and command), reveal and refusal, in `$PORTAL_HOME/broker.log`; `portal session log`. Revoking is instant: every call re-reads the sessions file |

Brokered sessions belong to the machine that made them (`$PORTAL_HOME/sessions.json`, 0600, token hashes only; ttl 8 h by default, 30 days at most). They need no daemon. They keep values out of model context and transcripts by default, which is the point: what a model sees is sent to its provider and can end up in logs. They are not a sandbox. A process running as you can read what you can, and masking only catches values verbatim (not, say, base64 of one). The model is told to reference secrets as `$NAME` and never print them.

## 9. Threat model (summary)

- **Defended:** a compromised relay or database, network attackers, a stolen laptop without OS login (keystore), MITM during pairing, a compromised release host or mirror (updates must match a manifest signed with the release key, and only move forward).
- **Not defended:** malware running as the user on an authorised device, or a malicious authorised teammate. We mitigate with scoping, audit and rotation prompts, not crypto.
- Crypto gets an external review before public beta.

---

## 10. Milestones

| # | Milestone | Done when |
|---|---|---|
| **M0** | Foundation: toolchains, Go module, monorepo, CI (lint, test, cross-compile darwin/linux × arm64/amd64), Tauri hello-world tray, `ui/` tokens | `make build` produces `portal` for 4 targets; the tray app opens with the v2 tokens |
| **M1** ✓ | Crypto core + PROTOCOL.md: device keys, keystore, sealing, signed chain, vault keys | Unit tests with fixed test vectors; tampered chain, wrong device and replay are all rejected |
| **M2** ✓ | Relay: device-signed requests, device registry, grants, signed vault log, WebSocket push, SQLite store, `portal relay`. OIDC sign-up gate deferred to the hosted relay | Two devices sync an encrypted file through a local relay (`internal/relay` tests, also against a live `portal relay --dev`) |
| **M3** ✓ | CLI MVP: `login`, `device add/ls`, `init`, `add`, `status`, `pull`, `push`, `resolve`, `run`, plus the round-tripping `.env` parser and key-level three-way merge | Laptop ↔ VPS stay in sync and a conflict is resolved from the CLI (`cmd/portal` end-to-end test: real binary, real relay, two machines) |
| **M4** ✓ | Pairing: `join` / `approve` with a word code + CPace PAKE, inject-only mode, checksum-verifying installer | A fresh VPS goes from zero to running `portal run -- claude` in under 60 seconds (`cmd/portal` test: install script → join → approve → run, about 0.5 s locally) |
| **M5** ✓ | Daemon: background service (launchd/systemd), watcher, worktree and clone auto-fill, shell hook, LocalAPI; offline cache, machine lock, head receipts | A new worktree gets its `.env` with no command run (`cmd/portal` test with the real daemon process) |
| **M6** ✓ | Desktop app: tray, Fleet, Project, Pairing, Conflict, Onboarding import (per DESIGN.md) | Every v2 screen works against the real LocalAPI (`internal/daemon` app-flow test; screens checked against a live demo fleet) |
| **M7** ◐ | Private alpha: revocation with key rotation, recovery kit, signed releases with `portal update` and daemon auto-update, release pipeline (signing, notarisation, app updater), relay deployment | 10 builders running it on their own fleets. Built and tested (`cmd/portal` recover/revoke and self-update end-to-end tests; relay image run locally). Before inviting testers (2026-12-15): a first-use walkthrough on a clean Mac home and a clean Linux container, and fixes from it; relay backups every 6 hours, a `/healthz` that checks the database, an uptime workflow; clients that notice a relay restored to an older state; the tester guide, [ALPHA.md](ALPHA.md). The alpha itself is next |
| **S1** ✓ | Sync rules for one person's machines ([SYNC-RULES.md](SYNC-RULES.md)): sources and followers, worktrees and filled clones hold their edits, a conflict holds one key instead of the whole file, an edit beats a delete | A follower never freezes on a conflict, and an edit in a worktree stays there until pushed (`internal/daemon` test with two source machines and a follower) |
| **M8** ✓ | Brokered mode: agent sessions, `portal mcp` (MCP over stdio), `portal get`, audit log; who-reads-what (access lists, machines limited to chosen projects, `portal access`, `portal delete`) | An agent runs a command with a secret it can't read, and a revoke stops it at its next call (`cmd/portal` MCP end-to-end test) |
| **A1** ✓ | Project rules: followers and who settles, set from any machine that sends, signed in the project's vault; the app's machine dialog and Machines tab; `portal device role <machine>`, `portal access settle` | A follower set from the laptop takes effect on the VPS, and the VPS can't undo it (`TestFollowerSetFromTheLaptop`) |
| **S2** ✓ | Machine values (`portal keep`), each-keeps-its-own as a resolution, `portal undo` and `portal log`, the app's Secrets table and history with Undo | Two machines run the same project on different PORTs with no conflict (`TestTwoMachinesTwoPorts`) |
| **T1** ✓ | Teams core: a project's owner shares it with other accounts as writers or readers (`portal team invite/accept/role/remove`), invites that admit a teammate to the relay, each account's personal copy and `portal share`, attribution by person, remove with a new key; the app's People tab and Share banner | Two accounts share a project; a writer's edit reaches the other only after `share`; removing the member rotates the key (`TestTeamShareAndRemove`, `TestTeamOfTwoAccounts`) |
| **T2** ✓ | Share conflicts (*mine or theirs* per key) and the override notice, admins, invites from the app, ask-for-access, service machines, the Team screen | A share that meets a teammate's newer value asks key by key; a CI runner joins as a team-owned reader and is removed with a new key (`TestShareClash`, `TestServiceMachine`, `TestAdmins`, `TestAskForAccess`) |
| **E1** ✓ | Environments, designed in [SYNC-RULES.md](SYNC-RULES.md) §4.10, built as E1a (the branch picks the environment), E1b (teams, restricted environments, service machines) and E1c (the app's switcher, branch rules, grant and revoke), then mirrors (one environment into several files) and the older-version warning: each environment its own vault, the branch picks the environment, restricted environments keep production to fewer people | A worktree on `main` gets production values and a feature branch gets development ones, with no command run; a writer who isn't let into production can't read it |
| **T3** ✓ | Teams that span projects, designed in [SYNC-RULES.md](SYNC-RULES.md) §4.11: one invite for every project a team has or is given later, access limited to chosen environments, `portal teams`, the Teams screen | Someone invited once gets a project given afterwards; limited to staging, they can't decrypt production; taken out, each project moves to a new key (`TestTeamGivesItsProjects`, `TestTeamLimitedToEnvironments`) |
| Later | Handing a project to another owner; web dashboard, Windows, history UI, dev DB snapshots, more config types (tfvars, kubeconfig) | |

## 11. Open decisions

- **Name and domain:** "Portal" is a crowded name. Check trademark and domain before public launch. `portal.sh` in the designs is a placeholder.
- **Licensing:** open-source client + relay (trust signal, self-host) vs. source-available. Recommended: open-source client and relay, hosted relay as the paid product.
- **Hosted relay region(s)** and data residency for teams.
