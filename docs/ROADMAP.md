# Portal — What's left, and what's left out

Recorded 2026-12-30, from a readiness review of `main` at alpha.11. The verdict then: **not ready for a public open-source launch, but close; not ready to sell.** The core does what the vision asks (an edit reaches the other machines in about two seconds, encrypted end to end, with nothing to configure), so most of what follows is about trust and running a service, not features.

When something here is done, delete it. When something new is put off, add it.

## Before an open-source launch

- [ ] **Choose a license.** The repository is public without one, so nobody may legally use, change or redistribute the code. ARCHITECTURE §11 recommends open-source client and relay, with the hosted relay as the paid product. *Owner's decision.*
- [ ] **A way to report vulnerabilities in private:** `SECURITY.md`, and private vulnerability reporting turned on in the repository's settings. For a secrets tool this comes before publicity.
- [ ] **Sign and notarise the Mac app** ([RELEASING.md](RELEASING.md)). Needs an Apple Developer ID. Until then the first thing a new user does is switch off a macOS safety check. *Owner supplies the credentials.*
- [ ] **Check the name.** "Portal" is crowded: trademark and domain (ARCHITECTURE §11).
- [ ] **Watch five strangers set it up** from the README alone, and fix what stops them.
- [ ] **GitHub settings:** protect `main`, turn on vulnerability alerts, mark alpha releases as pre-releases.

## Before charging for it

- [ ] **Ten outside builders on their own fleets:** M7's exit, still open. Nothing below matters if they don't stay.
- [ ] **An outside review of the cryptography,** promised before public beta (ARCHITECTURE §9). Point it at pairing first: the CPace library (`filippo.io/cpace`) is from 2021 and predates the final standard.
- [ ] **Self-service sign-up.** An account needs a registration token someone sends by hand. OIDC (GitHub first) was the plan. Then plans and billing.
- [ ] **Really delete.** `portal delete` writes a marker and the encrypted history stays; there's no way to delete an account; history is never pruned. Needed for privacy law, and to bound storage (about 2.7 KB per version of a small file).
- [ ] **Limits on the relay:** storage per account, and request rates beyond pairing's.
- [ ] **Privacy policy and terms.**
- [ ] **Survive losing the server.** Run the off-site backups (`deploy/relay`), try a restore for real, and build handing the relay back what it lost since the backup. Today those projects stop syncing.
- [ ] **Uptime monitoring that is on time.** GitHub runs the 15-minute `uptime` check 3 to 8 hours apart.
- [ ] **More than one relay server:** Postgres, and blobs in object storage. Not before one server is too small.

## Product

- [ ] **No new features until the ten builders have used what's there.** Teams, environments and project rules are about a quarter of the code and nobody outside has used them. Call them experimental, and lead with one person's machines.
- [ ] **Agent config in the home folder** (`~/.claude.json`, `~/.claude/`). The vision says "agent config", but only files inside a project sync; anything else is refused. Build it or keep the claim narrow, as the README now does.
- [ ] **First run without a relay address or token.** The Mac app now signs in without a terminal, but still asks for both. A default hosted relay and self-service sign-up would leave one button.
- [ ] **Team invites and recovery in the app's first run.** On a Mac with no account they still need the terminal (`portal team accept`, `portal recover`).
- [ ] **The sign-in screens on a signed build.** Checked against the real CLI, daemon and a local relay in a browser, and the app's side by tests; not yet by hand in a packaged app.

## Small things seen

- An inject-only machine shows as "7 behind" in Fleet, though `portal run` fetches the latest. It has no files to be behind on.
- **Someone new to a project can still be locked out, rarely.** A team lets them in, an admin's machine writes the member list before the owner's does, and that admin changes the key again before the owner's machine next syncs. The new person's machine then refuses the project with a "does not verify" error. The first half of this is fixed (`TestAdminListsFirst`); the rest means deciding whose key change a newcomer may believe, which belongs in the outside review.
- Offline, `portal run` uses its cached copy without saying how old it is.
- `portal run` doesn't expand `$VAR` or `${VAR}` inside values, as some dotenv tools do.
- `portal mcp` masks a secret in a command's output, but not an encoded one (base64, for example). A documented limit (ARCHITECTURE §8).
- A new file reaches a machine only once git ignores it there; until then it waits for `portal pull`. Deliberate (Portal never puts a secret where git could commit it), but it surprises people with `.mcp.json`.
- An env file with a multi-line backtick or single-quoted value needs this version on every machine that merges it: alpha.11 and earlier misread it.

## Left out on purpose

Good ideas that the tool doesn't need yet: Windows, a web dashboard, database snapshots, other config types (tfvars, kubeconfig), handing a project to another owner, more team features.
