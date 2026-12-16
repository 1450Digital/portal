# Portal — Sync rules and teams

Status: proposal, 2026-12-13. **S1 built 2026-12-14** (R1, R2, R3, R5 for one person's machines; see "As built in S1" under each rule). **S2 built 2026-12-14** (machine values, keep and unkeep, three-way resolve, undo, the activity feed; see "As built in S2"). **A1 built 2026-12-14** (project rules: followers and who settles; see "As built in A1" in §4.8). **T1 built 2026-12-14** (teams: owner and members, invite and accept, personal copies and share, remove and rotate; see "As built in T1" in §4). **T2 built 2026-12-14** (conflicts when sharing, the override notice, admins, invite from the app, ask for access, service machines, the Team screen; see "As built in T2" in §4.9). **E1 designed 2026-12-14** (environments; §4.10). **E1a built 2026-12-14** (environments chosen by branch, for projects only you use; see "As built in E1a" in §4.10). **E1b built 2026-12-14** (environments on team projects, restricted environments, grant and revoke, service machines per environment; see "As built in E1b"). **E1c built 2026-12-15** (environments in the app; see "As built in E1c"). **T3 built 2026-12-16** (teams that span projects; see "As built in T3" in §4.11). The decisions in §7 were taken with the recommended answers. Builds on [ARCHITECTURE.md](ARCHITECTURE.md) §6–7 and [PROTOCOL.md](PROTOCOL.md) §5.

This doc sets the rules for when a secret changed on one machine reaches the others, what happens when two changes meet, and how the same rules carry over to a team.

---

## 1. What happened before S1

| Situation | Behaviour now | Problem |
|---|---|---|
| You edit `.env` on any machine in files-on-disk mode | The daemon pushes it once it has been stable for a tick (about 1 s), to every machine | A quick local tweak (`PORT=3001`, a `DATABASE_URL` pointing at a local DB) spreads everywhere, agent boxes included |
| An agent edits `.env` in a worktree | Same: pushed to every machine | An agent can change a secret on every machine without anyone noticing |
| Two machines change different keys | Merged key by key | Fine |
| Two machines change the same key to different values | The **whole file** freezes on the machine that pulls second: it stops pulling and pushing until someone runs `portal resolve` there | On a VPS with no one at the keyboard, the agent runs on stale values for every key in the file until you SSH in |
| One machine deletes a key, another edits it | A conflict | Fine, but it could be settled without asking |
| A value should differ per machine | No way to say so (ARCHITECTURE §6 describes per-machine values; they aren't built) | Conflicts keep coming back for host-like values |
| Teammates | Not supported: a vault is shared only by the devices on one account's chain | — |

The rules below fix these without losing what makes Portal feel magic: **edit a file, and your machines have it.**

---

## 2. The model: three layers

Every value a machine sees comes from one of three layers. A more specific layer wins.

```
  machine   values for this machine only           (e.g. PORT, a local DATABASE_URL)
  ↑ wins over
  personal  values for all of *my* machines         (e.g. my own ANTHROPIC_API_KEY)
  ↑ wins over
  shared    values for everyone on the project      (e.g. STRIPE_SECRET_KEY)
```

- On disk there is still one plain `.env`: the **effective file**, which is shared ⊕ personal ⊕ machine, rendered by the daemon. Tools, frameworks and `portal run` see nothing new.
- For a solo project, *shared* and *personal* are the same people (you), so in practice there are two layers: everywhere, or this machine.
- **Where the layers live:**
  - *shared*: the project's vault, as now.
  - *personal* and *machine*: a new **personal vault** per account, granted only to your own devices. Machine values are kept per device id inside it (reserved paths `.portal/layers/<project>/<device>/<path>`, never written to disk). Teammates can't read your personal or machine values, and the relay can't tell any of this apart from other ciphertext.

*As built in S2:* machine values live in **the project's own vault**, at `.portal/machine/<device id>/<path>`, not in a personal vault per account. A machine can be limited to some projects (access lists), and one vault for all of an account's machine values would let it read the values of projects it was kept out of; inside the project vault, the access list and key rotation cover them with no new mechanism. Only the machine itself writes its layer; readers ignore a layer written by any other device. The *personal* layer is the same as *shared* until there are teammates, so it is left for T1, which should also move machine values somewhere teammates can't read (a personal vault per account and project, granted to that account's devices that read the project). *Done in T1:* on a shared project, each account's personal copy holds both its unshared values and its machines' values (§4, "As built in T1").

---

## 3. Rules for one person's machines

### R1. Machines are sources or followers

| Role | Edits on this machine | Default for |
|---|---|---|
| **Source** | Pushed automatically, as today | Machines you pair interactively (laptops, desktops) |
| **Follower** | Kept on this machine and reported as *drift*. They reach other machines only through `portal push` | Machines joined with `--follower` or `--inject-only` (VPSs, agent boxes) |
| **Inject-only** | No files on disk, so nothing to edit (as today) | Agent boxes where you can live without files |

A follower **never blocks on a conflict**: when the shared value moves, it takes the new value. If it had a local edit to that key, the edit becomes a machine value (R4) and the app says so. An unattended box is never frozen.

Set or change a role with `portal device role <name> source|follower`, or in the app.

*As built in S1:* the role is a setting of the machine itself (`portal device role source|follower`, run there; `portal join --follower` or `--source`). `install.sh` joins as a follower unless `--source` is passed. Machines that joined before keep sending. Until machine values exist (S2), a follower's edit to a key that changes elsewhere is held at the follower's value (R3) rather than made a machine value; either way the follower keeps its own value and keeps syncing everything else. The daemon reports the role (`role` in its status) and whether each checkout sends (`sends`).

### R2. Worktrees and auto-filled clones receive and don't send

Only a checkout you added yourself (`portal init` or `portal add`, or an import in the app) sends edits on its own. Worktrees and clones that the daemon filled in receive updates; their edits are held as drift until you run `portal push` there. Agents mostly work in worktrees, so this keeps an agent's `.env` edit from reaching every machine unannounced.

*As built in S1:* each checkout records its origin (`added` or `filled`). `portal init` or `portal add` in a filled checkout makes it send. Checkouts from before origins were kept count as filled only if they are linked git worktrees. `portal status` says why edits are staying.

### R3. A conflict blocks one key, not the whole file

When the same key changed differently on two source machines:

1. Everything else in the file merges and keeps syncing in both directions.
2. The conflicting key keeps **this machine's value**, held as a temporary machine value, so nothing running here breaks.
3. You're told on this machine (shell hook, tray, the app's Conflict screen) and on the other one ("your value for `X` conflicts with *laptop*").
4. Resolve with three choices instead of two:

| Choice | Effect |
|---|---|
| **Use mine** | Mine becomes the value everywhere |
| **Use theirs** | Drop mine; take theirs |
| **Each machine keeps its own** | Both become machine values (R4). Offered first when the key looks host-like (`PORT`, `HOST`, `*_URL` pointing at `localhost` or `127.0.0.1`) |

Never last-writer-wins for `.env` keys: clocks can't be trusted, and silently losing a secret is the worst outcome. (Other file types keep last-writer-wins plus a conflict copy, as now.)

*As built in S2:* *each machine keeps its own* makes the key this machine's own value (R4) and leaves the shared value as the other side's, rather than writing the other machine's layer: with two machines the effect is the same, and no machine writes another's values. The app offers it first for host-like keys. Telling the other machine is done by the record itself: every machine sees which keys a machine keeps (`portal keep`, the app's Secrets table).

*As built in S1:* the checkout keeps the held key names (never values) with the version both sides started from. The held value stays on disk and is left out of every push. A held key settles by itself when both sides end up with the same value. `portal resolve` offers *use mine* and *use theirs*; *each machine keeps its own* arrives with machine values (S2), and so does telling the other machine. Files that aren't `.env` still conflict as a whole on a source machine; a follower takes the new version and sets its own copy aside in `$PORTAL_HOME/set-aside`.

### R4. Machine values are explicit

- `portal keep PORT` makes the current value of `PORT` this machine's own. Later edits to it stay here.
- `portal unkeep PORT` goes back to the shared value.
- `portal status` lists kept keys per file. The app shows them on the Project screen with the machine that holds them.
- When the shared value of a kept key changes, the machine keeps its own value and gets a notice ("`DATABASE_URL` changed elsewhere; you keep your own here").

*As built in S2:* `portal keep KEY` or `KEY=VALUE` (several at once, `--file` for another env file), `portal unkeep KEY`, and *Keep own* / *Use shared* on the app's Secrets table, which shows each key's machines with their own value. A kept key's edits on a source machine are saved to its layer by the daemon; in a filled checkout or on a follower they wait for `portal push`, like other edits. Deleting a kept key from the file gives it back to the shared value (it is not deleted everywhere). Keep a key before changing it: a source machine sends an edit within a second, so a value edited first has already gone out (`portal keep PORT=3001` sets and keeps in one step). Other checkouts of the project on the same machine, new worktrees included, get its values. `portal run` and brokered sessions see them too. Not built: a notice when the shared value of a kept key changes (the history shows it).

### R5. Small conflicts settle themselves

| Case | Outcome |
|---|---|
| Same key, same new value | No conflict (as now) |
| Deleted on one machine, edited on another | **The edit wins**, and the delete is reported. A deleted secret is easier to delete again than a lost one is to recover |
| Deleted on both | Deleted |
| Added on both with different values | Conflict (R3) |
| Only a comment or the key order changed on one side | Merged; your local layout wins (as now) |
| File deleted on one machine, edited on another | The edit wins: the file stays, and a source pushes it back |

### R6. Every change is visible and can be undone

- The activity feed (app and `portal log`) shows each change as *file, key names, machine, time*, never values.
- `portal undo` reverts the last change this machine pushed, using history (kept 30 days). The app offers undo on each activity row.
- A pushed edit that only removes keys, or that changes more than half of a file's keys, asks for confirmation in the app first (on a source machine, the daemon holds it for up to 10 s with an *Undo* notification before pushing).

*As built in S2:* `portal log [file]` lists changes by key name, machine and time, including keys machines started or stopped keeping. `portal undo [file]` takes back the newest change this machine sent; the app's history has *Undo* on every change to a shared file, whoever made it. An undo reverts that one version key by key and keeps everything changed since; if a key it changed has changed again, it refuses. It is a new version, so undoing it redoes. History is the whole vault log (no 30-day limit yet). Not built: holding large or delete-only edits for confirmation.

---

## 4. Teams

### 4.1 The headline rule

> **Your edits always reach your own machines. They reach your team when you share them.**

On a team project, the daemon pushes your edits automatically, but into your **personal** layer. The team sees them only after `portal share` (or *Share* in the app, which shows the key names, masked values and who will get them). Solo projects work exactly as in §3, because you are the whole team.

The result:
- A tweak on your laptop never changes the other people's environments.
- Team conflicts happen only when someone shares, so there is always a person there to settle them. An unattended machine never has to.
- `portal status` shows "3 keys not shared with the team" so edits don't sit forgotten.

### 4.2 Members and roles

A team project's vault is granted to the devices of every **member**. A member is another account with its own device chain.

| Role | Can |
|---|---|
| **Admin** | Everything a writer can, plus invite and remove members, change roles, and restrict files (§4.6) |
| **Writer** | Share changes to the shared layer |
| **Reader** | Receive the shared layer and keep personal and machine values. Can't share |

Roles are enforced the same way device revocation is: membership entries are signed and stored in the vault log, and honest clients reject a `put` from a device whose member has no write role. The relay can't add a member or upgrade a role.

### 4.3 Invite and join

Same shape as pairing (PROTOCOL §8), so it reuses CPace:

1. Admin: `portal invite --role writer` → `5-maple-river`, which they send to the teammate however they like.
2. Teammate: `portal accept 5-maple-river`. Both sides prove they know the words; the admin sees the teammate's account name, GitHub login and devices, then confirms.
3. The admin's device appends `member-add` (account id, chain root, role) to the vault log and grants the vault key to every active device on the teammate's chain.
4. When a member adds a device later, any of **their own** devices grants it the team vault's key. The grant rule (PROTOCOL §5.1 rule 2) widens from "granter on my chain" to "granter on a member's chain, granting to a device on that same chain".

A teammate who clones a repo they don't have access to sees "*pa-access* is on Portal: ask for access?" in the shell hook. That sends a request the admins see in the app.

### 4.4 Removing a member

`portal team remove <member>`: appends `member-remove`, then rotates the vault key (PROTOCOL §5.3; same flow as revoking a device). After that, Portal lists the shared keys that member could read so the real secrets can be rotated at their source, ticking each one off as it changes.

### 4.5 Conflicts in a team

- **Share against a moved base:** the sharer sees the conflict at once, key by key, with *use mine / use theirs*, and can't share that key until it's settled. Their own machines carry on with their value in the meantime (it's in their personal layer).
- **Teammate changes a shared key you override:** your value still wins on your machines, and you get a notice ("Sara changed `STRIPE_SECRET_KEY` for the team; you're overriding it. Drop your value?").
- **Attribution:** every entry is signed by a device, so the feed names the person and the machine ("Sara · sara-mbp").

### As built in T1

- **Owner, not admins.** A project belongs to the account that put it on Portal. Only the owner's machines that send invite, remove, change roles, set the rules (A1), give or take machines' access and delete the project. Members are **writers** or **readers**. More admins than the owner is left for later; the owner can't hand the project over yet.
- **Members** are a signed file in the project's vault, `.portal/members.json`, replayed like the rules (PROTOCOL §5.7). An entry by an account that isn't in it makes the log invalid; a reader's write, or a member's write to the project's own records, is in the log but counts for no one. Only the owner's machines start a vault or change its key, and the relay refuses the rest too.
- **Invite and accept:** `portal team invite --role writer` shows a code and the relay to use; the teammate runs `portal team accept <code> --relay <url>`. On a machine with no account, that makes one with a one-time ticket inside the invite, so nobody hands out the relay's registration token. Each side pins the other's account ID from the code exchange. The teammate sees the project, the inviter's name and the role before joining; the inviter sees who joined.
- **Joining reads from now.** On accept, the owner's machine moves the project to a new key that the member's machines get, and writes the current files again under it. A member reads the project as it is from then on: not its history, and never anyone's machine values (which moved to each account's own copy).
- **Personal copies.** On a project that is or was shared, each account syncs with its own copy (a personal vault, kind `personal`, only its machines read it). Edits reach the account's machines at once; new shared versions merge into the copy key by key, and on a clash the copy keeps its value, because it was never shared. Machine values (`portal keep`) live in the copy too.
- **Share:** `portal share` (all), `portal share PORT STRIPE_KEY` (those keys) or *Share with the team* in the app. `portal status` and the app say how many keys aren't shared. Readers can't share; their edits stay on their machines.
- **Remove:** `portal team remove sara` or *Remove…* in the app's People tab: the member list drops them, the relay stops serving them, the project moves to a key their machines don't get, and Portal lists the keys they could read. Their machines stop syncing the project with "you were taken out of Mo's project"; their files stay. `portal team role sara reader` changes a role (no new key: they already read it).
- **Attribution:** status, history and the activity feed name the person and the machine for teammates' changes ("Sara · sara-mbp"), and the machine alone for your own.
- **Not built yet** (T2, §4.9): conflict prompts when a share meets a teammate's newer value (the copy's value wins locally, and share sends it over theirs), the notice when a teammate changes a key you override, ask-for-access, more admins, service devices. The app shows members and roles, removes people and shares; inviting starts in the terminal because the code has to reach the teammate.

### 4.6 Restricted files (later)

*Re-planned 2026-12-14:* not built as a feature of its own. Environments (E1, §4.8) do this: production is a vault of its own, and who reads it is that vault's members and access list.

*Since this was written:* who reads which project is now chosen per machine (access lists, `portal access`, `portal approve --only`; README "Who can read what"). Restricted files and team-owned machines should build on those lists rather than add a second mechanism. Agents also have brokered sessions now (`portal session`, `portal mcp`): a team-owned agent box can use secrets without its agents reading them.

Production secrets are usually for fewer people. A project can have more than one vault: the default vault, plus a **restricted** vault holding chosen files (`.env.production`, `terraform/prod.tfvars`) and granted only to the members picked. It uses the same log, rules and rotation, just a different key. `portal restrict .env.production --to admins`.

### 4.7 Team-owned machines (later)

A CI runner or shared agent box belongs to the team, not a person: an admin pairs it as a **service device** (always a follower or inject-only, reader role). Removing it rotates the vault like any device.

### 4.8 Requirements added 2026-12-14

These come from the product owner and shape S2 and the team work. They aren't designed in detail yet.

1. **Environments, chosen by branch.** One project holds several versions of each secret, one per environment (production, staging, development…). A checkout's environment follows its git branch: `main` might get production values and every other branch development ones, with a per-project mapping an admin sets (`main` → production, `staging` → staging, `*` → development). When a checkout switches branch, the daemon writes that environment's values. So the layers of §2 sit inside each environment: shared, personal and machine values per environment.
   - Each environment is likely a vault of its own (its own key), so that limiting who reads production is the same mechanism as limiting who reads a project: access lists, which exist now. This replaces "restricted files" (§4.6) as the way to keep production to fewer people.
   - *Designed 2026-12-14:* see §4.10.
2. **The admin decides who reads what and who sends.** Which members and machines read each project and environment, which machines are followers, and which members are writers or readers, are set by an admin and signed, not chosen by each machine for itself. A machine can't make itself a source or give itself access.
   - Today a machine's role is a local setting (`portal device role`, S1). It should move into the project's signed access record (`.portal/access.json`, next to the list of readers), so it can be set per project from any admin machine or from the app, and can't be changed by the machine it applies to.
3. **The admin decides who can settle conflicts.** Settling a conflict on shared values is a permission per project and environment: by default admins and writers, and for production admins only. Anyone else can take the shared value or keep their own personal or machine value, but can't push theirs over it.

*As built in A1* (one account, before teams):
- **Where:** each project's rules are a file in its vault, `.portal/policy.json`: the machines that follow and the machines that may settle conflicts with their own value (none listed: every machine that sends). Every write is signed, and every machine replays the versions the same way. Readers are the access list from M8, unchanged.
- **Who is an admin:** with one account there are no members yet, so a project's admins are its machines that aren't followers. A version of the rules counts only if its writer was an admin under the version before, or if it only makes its writer a follower (anyone may step down, nobody may step up). Any other version is ignored by every machine, the writer's own included, and shown as an ignored change in the history and on the Machines tab. The last machine that sends can't become a follower. On a shared project, that means the last one of the owner and the admins (fixed 2026-12-15): a teammate's machine that sends can't make a follower a source again, so it doesn't count. `portal device role` and the app's Settings check every project before changing any, and a refusal in one changes none.
- **What an admin does:** `portal device role vps follower` (every project, from any machine that sends; `--project` for one), or *sends / follows* per project in the app's machine dialog; `portal access settle laptop` or *only chosen* on the project's Machines tab. A follower's Portal refuses to change the rules, give or take access, delete the project or choose which machines get new projects.
- **The machine's own setting** (`portal join --follower`, S1) now only seeds the rules: a follower writes itself into each project's rules the first time its daemon syncs it, and from then on the rules decide. `portal device role source` on a machine an admin made a follower is refused. A project a machine gets later (new, or given to it) makes it a follower there if it follows in any other project.
- **Who settles:** a machine that may not settle can take the shared value, or keep its own as a machine value (`portal resolve --each`), but `--mine` is refused and the app greys out its own side. On a follower, a clash becomes its own value anyway (S2).
- **What this doesn't stop:** every machine of one account holds the project's key and the account's device chain. A machine running a changed build can still write files, grant the key to another device or revoke devices; honest machines ignore its rules changes, but not those. Binding another *person* is T1's job: member roles signed in the vault, and chain links only an admin member may add. Per-environment rules wait for E1.

### 4.9 T2, re-planned 2026-12-14

What T1 left for later, now that restricted files belong to environments (E1):

1. **Conflicts when sharing** (§4.5). Sharing a key that a teammate changed since your copy's base asks, key by key, *use mine* or *use theirs*; that key isn't shared until it's settled, and your machines keep your value meanwhile. Unrelated keys share at once. The same in `portal share` (`--mine` / `--theirs` per key, or a prompt) and the app.
2. **The override notice** (§4.5). When a teammate changes a key that you've kept a value of your own for, Portal says so ("Sara changed `STRIPE_SECRET_KEY` for the team; you're keeping your own. Drop yours?") in `portal status`, the shell hook and the app.
3. **More admins.** The owner can make a member an **admin**, who may invite, remove, change roles and set the project's rules (A1), as §4.2 describes. Members entries by an admin's devices count as the owner's do; key rotation stays with any admin. Open: whether the owner can hand the project over, and what happens when the owner's account is gone.
4. **Invite from the app.** The People tab starts an invite and shows the code and the command for the teammate, and waits for them like `portal team invite`.
5. **Ask for access** (§4.3). A clone of a project you aren't in says "*api* is on Portal: ask for access?" (shell hook, `portal status`, the app). The request reaches the project's admins in the app, who answer it like an invite; refusing tells the asker no more than "not now".
6. **Service devices** (§4.7). A CI runner or shared agent box belongs to the team: an admin pairs it to the project as a reader that follows or only injects, owned by the team rather than a person. It reads only the projects it's given; removing it moves them to a new key.
7. **The Team screen.** One place in the app for everyone you share with: per person, their projects and roles; per project, open invites and requests.

Exit test: a share that meets a teammate's newer value asks *mine or theirs* key by key, and a CI runner joins as a team-owned reader and is removed with a new key.

### As built in T2

- **Clashes.** When a new shared version changes a key, each account's copy compares it with its own: if the copy has a value of its own that differs, that key is a **clash**, recorded in the copy (`.portal/clashes.json`, so all the account's machines see it). Likewise for a key any of the account's machines keeps (`portal keep`) whose kept value now differs from the team's: that's the **override notice**, shown on that machine. Both name who changed it ("Sara · sara-mbp"). A clash ends when it's settled, or when the values match again.
- **Share holds clashed keys back.** `portal share` shares everything else and lists each clashed key with who changed it; `portal share --mine PORT` shares yours over theirs, `--theirs PORT` takes theirs into your copy. There is no interactive prompt: the command says which flag to add. In the app each clash is a banner on the project with *Use theirs* and *Share mine* (readers get only *Use theirs*). The override notice has *Keep mine* (`portal keep`, which dismisses it) and *Use theirs* (`portal unkeep`). `portal status` and the shell hook show both.
- **Admins.** The owner makes a member an admin (`portal team role sara admin`, or *admin* in the People tab). An admin invites, removes writers and readers, changes their roles, sets the project's rules (A1) and moves the project to a new key. Only the owner makes or unmakes admins, removes an admin, gives or takes the owner's machines' access and deletes the project. The relay holds the admin list (it lets admins' machines change members and grant keys) but can't make anyone an admin: a member list that changes the admins counts only if the owner wrote it, on every machine. Someone an admin invites trusts the owner on the admin's word until they've read the member list (PROTOCOL §5.7).
- **All their machines.** Accepting on one machine counts for all of that account's: those it has now, those it adds later, and one brought back with the recovery kit. A machine approved for chosen projects (`portal approve --only`) gets a shared project like any other, and trusts its owner for that project alone (PROTOCOL §5.7).
- **Invite from the app.** *Create invite code* in the People tab (writer, reader or service machine) shows the code and the exact command for the teammate, waits beside the daemon's loop, and says who joined. The code works once, for ten minutes; *Cancel* ends it.
- **Ask for access.** In a clone of a project you aren't in, `portal pull` and `portal status` say so and point to `portal team ask`, which asks everyone you already share a project with. The relay carries the request, signed and sealed to each of their machines, only between accounts that share a project (PROTOCOL §8.4). Whoever runs that project (owner or admin) sees it in `portal team requests`, on the project's page and the Team screen, and answers: `portal team approve sara --role reader`, `portal team decline sara`, or the buttons. An approval adds them like an invite; `portal team ask` (or `--check` later) shows who approved and whose project it is before using it. A decline says "not now" and nothing more. Requests and answers expire after seven days. The shell hook doesn't suggest asking yet.
- **Service machines.** `portal team invite --service` (or *service machine* in the app) invites a CI runner or agent box as a reader the team owns. It accepts with a new account of its own (`portal team accept <code> --relay <url>`; a person's account can't take a service invite), runs inject-only (secrets never on its disk: `portal run -- <command>`), and its name for the team is its machine name. It can't be made a writer or admin. Removing it moves the project to a new key, like removing a person.
- **The Team screen** lists everyone you share with across projects, each with their role per project, the service machines, and anyone asking to join; the sidebar counts open requests.
- **Not built:** handing a project to another owner, or what happens when the owner's account is gone; the shell hook's ask-for-access hint.

### 4.10 E1: environments, designed 2026-12-14

Proposal, for review before building. It answers the open questions of §4.8 item 1 and takes over restricted files (§4.6).

#### What an environment is

- **An environment is a vault of its own**, with its own key, member list, access list and rules. A project starts with one environment, **development**: the vault it has today, unchanged. `portal env add staging` makes another.
- **The project's environments and the branch mapping** are a signed record in the development vault, `.portal/environments.json`: each environment's name and vault, the ordered branch patterns, and which environments are restricted. Those who run the project (owner and admins, §4.9) write it, with the same counting rules as the project's other records (PROTOCOL §5.7). Everyone in the project can see the environments' names, including ones they can't read.
- **An environment vault** records its project and name (kind `environment`), so a machine that reads it knows where it belongs. It holds the same kinds of files as development: the shared values, each machine's kept values (`.portal/machine/…`), and on a shared project each account's personal copy. So keep, unkeep, share, clashes, undo and history all work inside an environment and never cross between two.
- **Why not one vault with per-environment values:** keeping production to fewer people has to mean fewer people hold its key. Separate vaults make that the access list and members Portal already has, so there's no second permission system.

#### Which environment a checkout gets

1. **A pin**, if the checkout has one: `portal env use staging`, until `portal env use --branch`. This is for running locally against staging on purpose, and for a detached HEAD.
2. **Otherwise the branch**, matched against the project's patterns in order. A pattern is a branch name (`main`) or a glob (`release/*`). The first match wins.
3. **Otherwise development.** A branch with no mapping and a detached HEAD both get development.
4. **If this machine can't read the environment chosen**, because the account isn't in it or this machine isn't in its access list, the checkout gets development and says so: "main → production (not on this machine): development values". The exception is a service machine (§4.9), which gets an error instead: a CI runner or deploy box that silently ran with development values would be worse than one that stops.

**No mapping is set by default.** Until someone maps a branch, every checkout stays on development, exactly as today. `portal env add production` suggests mapping the repository's default branch (from `origin/HEAD`, else `main` or `master`), and asks before applying it; the app shows the same suggestion with a tick box. A checkout on production is shown as such everywhere: in `portal status`, the shell hook, and the app's checkout list, in the warning colour. That way a laptop on `main` running the dev server against production is never a surprise.

#### On disk

- **Same files, different values.** Each environment holds its own versions of the project's files under the same paths: `.env` on `main` has production values, and on a feature branch development ones. Apps read one `.env`, and that's the point of following the branch. Writing `.env.production` next to `.env` instead wouldn't change what `npm run dev` reads.
- An environment can have files the others lack. On a switch, Portal removes the old environment's files that the new one doesn't have, but only if they're unchanged since Portal wrote them; otherwise it holds the switch (next point).
- **A switch never loses an edit.** If the checkout has edits that haven't been sent, a held conflict, or kept edits in a filled worktree (R2), Portal doesn't switch. It says "on main (production), but `.env` holds unsent development edits: `portal push` or `portal undo` first". It switches once they're sent or dropped.
- Files Portal manages are already ignored by git, so git's own checkout never touches them, and nothing Portal writes is committed.

#### When the branch changes

- The daemon reads each checkout's `HEAD` on its one-second tick; each worktree has its own. It switches when the branch has been the same for two ticks and git is idle: no rebase, merge, cherry-pick or bisect in progress, and no `index.lock`. During a rebase the HEAD is detached anyway, and Portal waits for the rebase to end.
- Processes already running keep the values they started with; Portal can't change another process's environment. After a switch the shell hook says "`.env` now has production values: restart anything that read it". `portal run` reads the environment when it starts, so it's always current.
- With no daemon running, `portal pull` and `portal run` choose the environment the same way at the moment they run.

#### Starting an environment

- `portal env add staging` starts as a **copy of development**: the same files and values, which the team then edits. A missing key breaks an app more confusingly than an old value. `--from staging` copies another environment, and `--empty` starts with nothing.
- Portal then shows which keys still have the values they were copied with ("12 keys still have development values"), in `portal env` and the app, until each one is changed or marked as meant to be the same. Key names only, never values.
- **Why copy, not inherit:** if production inherited every key it didn't set, then changing a development value would quietly change production. Copies stay apart; `portal env diff development production` lists the keys that differ or are missing (names only).

#### Who reads an environment

- **Open environments** (the default) are read by everyone in the project, with their project role.
- **Restricted environments** (`portal env add production --restricted`, or a switch in the app) are read by the owner and the admins, plus members chosen by name: `portal env grant production sara --role reader`. A member's role in a restricted environment can be lower than in the project. `portal env revoke production sara` takes them out and moves production to a new key; taking someone out of the project takes them out of every environment.
- **The owner and admins read every environment**, because running an environment means granting its key, and only a holder of the key can grant it. Keeping an admin out of production isn't possible in E1; make them a writer instead.
- **Machines:** an open environment goes to the machines that read the project. A restricted one starts on the machine that created it only; add others with `portal access add vps --env production`. So a laptop can stay off production while the deploy box reads it.
- **Settling conflicts:** each environment has its own rules (A1). In a restricted environment only the owner and admins settle by default (§4.8 item 3).

#### Agents and service machines

- **An agent session belongs to one environment:** that of the checkout where it's made, or `portal session new --env production`. It never follows a branch switch; its scope is fixed when it's made.
- **A service machine is invited to chosen environments:** `portal team invite --service --env production`. With one environment, its `portal run` uses that one, whatever the branch. With several, it follows the branch mapping, and `portal run --env staging` chooses explicitly. A service machine never falls back to development (see above).
- `portal run --env` and `portal env edit production .env` work on an environment other than the checkout's (what's on disk follows the branch or `portal env use`). The last opens the file in `$EDITOR` from a private temporary copy (mode 0600, under Portal's own directory), shares it on save and then deletes the copy, so production can be changed without switching branches.

#### Commands and the app

| Command | Does |
|---|---|
| `portal env` | The environments, the mapping, and which one this checkout is on and why ("branch `main` → production") |
| `portal env add <name> [--restricted] [--from <env> \| --empty]` | A new environment; suggests a mapping for production |
| `portal env map <pattern> <env>` / `unmap <pattern>` | Edit the mapping (owner and admins) |
| `portal env use <env>` / `use --branch` | Pin this checkout, or follow the branch again |
| `portal env grant <env> <member> [--role]` / `revoke <env> <member>` | Who reads a restricted environment |
| `portal env diff <a> <b>` | Keys that differ or are missing, names only |
| `portal env edit <env> [file]` | Change an environment's values without switching branch |
| `portal env remove <name>` | Delete an environment (not development), like deleting a project |

In the app, the project page gets an environment switcher above the tabs. Secrets, Machines, People and History then show the chosen environment, and a restricted one you're not in shows as locked. Each checkout row says its branch and environment. The Team screen shows who reads which restricted environments.

#### Existing projects and older versions

- **Nothing moves.** Every project's vault becomes its development environment, with no mapping. Until someone adds an environment and maps a branch, Portal behaves exactly as now.
- **Older clients** (alpha.6 and earlier) already ignore vaults that aren't projects, so they never see environment vaults. They keep every checkout on development. That's safe: they can't write production values anywhere, nor read them.
- **One gap with older clients:** when an older client revokes a machine or removes a member, it rotates only the development vault. So every E1 client rotates any environment it runs as soon as it sees a revocation or removal since that environment's key (the rotate-after-revoke the daemon already does for projects, extended to environments). Until such a machine syncs, the revoked machine could still read new production values. Upgrading the machines that run a restricted environment closes the gap; `portal env` warns when one of your machines reports an older version.
- **The relay needs no change.** Environment vaults are ordinary vaults with members.

#### Not in E1

- Keeping an admin out of an environment.
- Per-environment branch protection. For example, "only CI may write production": possible later as a rule that production has no writers but service machines.
- Environments without git (a folder with no repository): those stay on development, or use a pin.
- ~~Rendering one environment's values into several files~~: built after E1c as mirrors (below).

#### Order of work and tests

1. **E1a, the core:** environment vaults and `environments.json`, choosing an environment (pin, branch, fallback), the daemon's switch with its holds, `portal env` add, map, use and diff, `--env` on pull and run. Tests: `TestBranchPicksEnvironment` (two worktrees of one repo, on `main` and a feature branch, get different values with no command), `TestSwitchHoldsUnsentEdits`, `TestSwitchWaitsForRebase`.
2. **E1b, restriction and teams:** restricted environments, grant and revoke with a new key, per-environment roles, machine access and rules, sessions and service machines per environment, rotation after an older client's revocation, `portal env edit`. Tests: `TestRestrictedEnvironment` (a writer not let into production gets development on `main` and can't fetch production's key from the relay), `TestServiceMachineNeverFallsBack`.
3. **E1c, the app:** the environment switcher, checkout rows, the copy notice, grant and revoke, and the Team screen.

#### As built in E1a

- **Environments** are vaults of kind `environment`, listed with the branch rules in the project's `.portal/environments.json` (PROTOCOL §5.8). `portal env add production` copies development (`--from`, `--empty`), and for production offers to map the default branch. `portal env map main production`, `portal env unmap`, `portal env use staging` and `use --branch`, `portal env diff`, and `portal env` (the environments, the branch rules, which one this checkout is on and why, and how many keys still have the values they were copied with).
- **Choosing and switching** work as designed: pin, branch rule, else development; a machine not on the environment gets development and says so. `portal pull` switches first; the daemon switches within about two seconds of a branch change, once git is idle, and holds the switch over unsent edits, held conflicts, kept edits in a filled worktree, and files on disk that Portal didn't write. `portal status` and the shell hook say which environment a checkout has, why, and why a switch is held; for two minutes after a switch the hook says to restart what read the old values.
- **Machines:** an environment is read by the project's machines. Giving a machine the project, or taking it off, does the same for its environments; a machine can be taken off one environment alone with `portal access remove` there (a checkout on that environment's branch then gets development).
- **`portal run`** uses the checkout's environment, switching first if nothing would be lost; `portal run --env production` reads another environment from the vault without touching the disk. There is no `portal pull --env`: what's on disk follows the branch or the pin (`portal env use`).
- **Only for projects you didn't share yet** (lifted by E1b, below).
- Tests: `TestBranchPicksEnvironment` and `TestEnvironmentNotOnThisMachine` (engine), `TestBranchSwitchesEnvironment` (live daemon: a worktree on a feature branch gets development, moved to a release branch gets production with no command, and an edit holds the switch back).

#### As built in E1b

- **Team projects.** An environment's vault has its own signed member list, which follows the project's: an open environment is read by everyone in the project with their project role; a restricted one by the owner, the admins and members granted by name. The owner's and admins' machines bring every environment in line after each change to the team (invite, role, removal, ask for access), and their daemons do it again whenever the project's member list or environment list moves on, which covers changes made by an older client. Anyone taken out of an environment, by revoke, removal or losing admin, moves it to a new key; anyone let in reads it from then on, not its history.
- **Each account keeps its own copy of each environment** (personal copies, §4), so share, keep, clashes and undo work inside an environment as in development, and never cross between two. A switch moves the checkout from one copy to the other with the same holds as E1a.
- **Who does what.** Only the owner adds and removes environments: the relay files a vault under the account that makes it. The owner and the admins map branches, restrict and open (`portal env restrict`, `portal env open`), grant (`portal env grant production sara [--role reader]`, never above the project role) and revoke (`portal env revoke`, which lists the keys they could read). An admin's changes to an environment's list count for a teammate's machine on the project's word until the environment's own list is in force, as an admin's invite does for a project.
- **Machines.** A restricted environment starts on the machine that made it and the recovery kit; `portal access add vps --env production` adds others, and giving a machine the project doesn't give it a restricted environment. A granted teammate's machines that read the project get it. Taken out of the environment a checkout is on, a machine goes back to development once nothing would be lost, rather than leaving the project.
- **Service machines:** `portal team invite --service --env production` invites one to chosen environments; it also reads development, where the list of environments is. With one environment it uses that one whatever the branch. It never falls back: a branch mapped to an environment it can't read stops `portal pull` and `portal run` with an error, and `portal run --env staging` chooses explicitly.
- **Agent sessions** keep the environment of the checkout they're made in, or `portal session new --env production`.
- **`portal env edit production [.env]`** opens the file in `$EDITOR` from a mode-0600 copy under Portal's own folder, shares it on save (refused if it moved meanwhile), and deletes the copy. **`portal env remove staging`** (owner) unlists it with its branch rules; checkouts on it go back to development.
- **Revocations** move environments to a new key too: the daemon's rotation after a revoked machine now covers environment vaults.
- **Team commands act on the project**, whichever environment the checkout has: `portal team` and `portal delete` always mean the project.
- **Not built:** marking a copied key as meant to be the same (the count of keys still equal to their source is shown). The warning about machines on older versions came after E1c (below).
- Tests: `TestRestrictedEnvironment` (a writer not let into production gets development on `main` and can't fetch its grants from the relay; granted as a reader she reads it and can't share to it; revoked, a new key and development again; removed from the project, out of staging too), `TestServiceMachineNeverFallsBack` (a deploy box invited to production uses it on any branch and can't read staging; a CI runner on `main` stops instead of falling back, and reads staging when chosen), `TestAdminRunsEnvironments` (an admin reads production, grants it to a writer who reads it on her word, and loses it when unmade).

#### As built in E1c

- **The switcher.** A project with environments shows them above its tabs, production in the warning colour, a lock on a restricted one, and a dot on those a checkout here has. Choosing one makes Secrets, Files, Machines, People and History that environment's: its values (masked), machines and rules, who reads it, and its changes, which undo inside it. The page opens on the environment of this machine's checkout.
- **Branch rules** sit under the switcher ("main → production, anything else → development"); the owner and admins map a branch (a name or a pattern, going first) and remove a rule there.
- **Adding** (the owner): a name, a copy of a readable environment or empty, restricted or not, and for production a tick box to map the default branch, ticked. The owner removes an environment from the side panel.
- **The copy notice:** an environment copied from another says which keys still have the values they were copied with. Names only.
- **Locked:** an environment this machine can't read shows why ("restricted, and you're not in it", or "not on this machine" with the command to give it access) in place of its tabs.
- **People, per environment:** an open one lists the project's people with their project roles; a restricted one, those who read it, a way to take a member out (new key, and the keys they could read), and the project's other members with "Grant as reader" and, for a writer, "Grant as writer". Restricting a shared environment asks first, since everyone but the admins loses it. Inviting a service machine can choose its environments.
- **Checkout rows** say the branch and the environment ("main → production"), why a switch is held, and when the branch maps to an environment this machine can't read. "Change" pins the checkout to an environment or makes it follow its branch again; the daemon switches it within seconds, with the usual holds.
- **The Team screen** lists each restricted environment and who reads it.
- **LocalAPI:** the model has each project's `envs` (environments, each with its own view, branch rules, what this machine may change), each checkout its `branch` and `env_pinned`; `POST /v1/envs` adds, removes, maps, unmaps, restricts, opens, grants, revokes and pins; `POST /v1/invite` takes `envs` for a service machine.
- Tests: `TestAppEnvironments` (daemon: an environment added from the app with its branch, the model's views, copy count and checkouts, a pin back to development, refusals, and removal).

#### Built after E1c (2026-12-15)

- **Machines on older versions.** Each machine's receipts now say which Portal it runs, signed (PROTOCOL §5.6), and the relay serves receipts as stored so the field reaches clients. A machine whose receipt reports no version runs alpha.6 or earlier. On a project with environments, `portal env` and the app's environment bar name the project's machines that do, and say what it means: a revocation or removal made from one of them moves only development to a new key until a newer machine syncs, so update them. The Fleet screen marks such a machine "older portal" and its dialog shows each machine's version. Nothing is said while the relay doesn't pass versions on (a relay from before alpha.7), nor about machines that never synced the project.
- **One environment into several files: mirrors.** `portal env mirror .env .env.local` makes every checkout of the project write `.env` again at `.env.local`; `--keys 'NEXT_PUBLIC_*'` writes only those keys of a `.env` file, for a package of a monorepo (`portal env mirror .env apps/web/.env --keys 'NEXT_PUBLIC_*'`). `portal env unmirror .env.local` stops it. The owner and admins set mirrors, like branch rules; they're part of `environments.json`, so every checkout gets the same ones, and they work on projects with development only.
  - A mirror follows the file as it is on disk in that checkout, whatever its environment: on `main` it has production values. It's written after each pull, push and switch, with a first line saying where it comes from.
  - A mirror is output only: Portal never reads it back, sends it or merges it. So Portal writes one only where git ignores the path, and only over what it wrote itself (or a file that already has exactly that). A mirror edited by hand, or a file that was there before, is left alone and `portal status` says so; deleting it lets Portal write it again. Unmirrored, a mirror is deleted where it is still what Portal wrote.
  - A path that's a mirror can't also be synced (`portal add` refuses it), a mirror can't be mirrored, and paths stay inside the checkout, out of `.git` and `.portal`. Inject-only machines write none.
  - `portal status` and `portal env` list each mirror and how it stands; the app's Files tab lists them with their state here, and the owner and admins add and stop them there.
- Tests: `TestReceiptsReportVersions` (engine: versions verified, a machine back on an older receipt is listed, a forged or foreign version doesn't count), `TestMirrors` (engine: whole and some keys, production values after a switch, an edit left alone until deleted, a tracked path never written, refusals, removal), `TestAppMirrors` (daemon: set and stopped from the app).

### 4.11 Teams that span projects, designed 2026-12-16

Until now "team" meant the people of one project. Someone who works on five projects had to be invited five times, and taken out five times. A **team** has a name and people, and is given projects: whoever is in it gets what it's given, now and later. PROTOCOL §5.9 has the records and who checks what.

#### What a team is

- **Anyone can create one**, and have several. Whoever creates it owns it; the owner can make members *admins* of the team, who invite, remove and rename. Only the owner makes admins and deletes the team.
- **Inviting someone** is one code, as for a project (§4.3): it works once, for ten minutes, and makes an account for someone who has none. The person sees the team's name and what it reaches before joining. From then on they get every project the team is given, without another invite.
- **Being in a team gives no say over projects.** Team admins decide who is in the team; a project's owner and admins decide what a team gets of it. Giving a team a project therefore also means trusting its owner and admins to choose who reads it, and the app says so.

#### Giving a team a project

- **Who:** someone who runs both the project and the team (owner or admin of each). Taking a project off a team needs only running the project.
- **The project's owner has to be in the team.** Only their machines let a team's people in: someone new has no reason to trust anyone else's word on a project. When an admin gives the project, its people get it at the owner's next sync, and until then it says *"waiting for Mo"*. Taking people out doesn't wait for the owner.
- **Role:** writer or reader. Admins of a project are made by name, by its owner, as before.
- **Which environments:** *every open environment*, including ones added later, or *chosen ones*. Restricted environments (§4.10) are reached only when chosen.
- **Development is always included.** A project's development environment is the project's own vault, where its list of environments, branch rules and rules live, so nobody can use a project without its key. "Only staging" is therefore *development and staging*, and every place that shows a limit says both. The limit on the others is real: the team's people are never given their key and the relay won't serve them.
- A project whose development values the team shouldn't see needs those values moved to a restricted environment, or a project of its own.

#### One person, several ways in

Someone can be in a project by name and through any number of teams. Portal records which (PROTOCOL §5.9, `people`):

- **The highest role wins**, per environment: a reader of the project whose team writes staging writes staging and development, and still only reads production.
- **Leaving one way in keeps the others.** Out of a team, off a team, or a team deleted: those who came through it lose what only it gave them, and the projects and environments they lose move to a new key. Someone also there by name, or through another team, stays with the role that's left; if they lose nothing they read, no key changes.
- **Taking someone out of a project by hand always sticks**, also when their team still has it: they're *kept out* of that project until someone lets them back in. The same goes for one restricted environment.

#### Who does the work, and when it's unfinished

The machines of those who run a project add and remove its people (§4.2). When a team changes, each project follows when such a machine next syncs: at once on the machine that made the change, within seconds on others that are on.

- **A project that can't be reached** (relay down, an error on that project) doesn't stop the others. It stays *not done yet*, with the reason, on the team's page and in `portal teams show`, and every sync tries it again. Until it's done, someone removed can still read that project, and Portal says that too.
- **Closing Portal halfway** loses nothing: what's left to do is worked out from the signed records each time, not from a list kept aside, so any machine that runs the project finishes it, and doing it twice changes nothing.
- **Two admins at once** end up in the same place: every write is refused if the project moved on, and decided again.

#### Older versions

alpha.9 and earlier know nothing of teams. What they do with a project a team has:

| An older machine… | What happens |
|---|---|
| of an owner or admin invites, removes or changes someone, and rewrites the member list | The people who came through a team stay in it. The records of *why* are kept apart, and a version it writes back out of date is ignored |
| takes out someone who came through a team | They're out, with a new key, and stay *kept out* |
| raises the role of someone who came through a team | It counts as a role given by name |
| lowers it | The team's role comes back at the next sync of a newer machine |
| adds, opens or restricts an environment | Limited people stay out of it: to an older version they look like a service machine invited to chosen environments |
| has a person whose role in one open environment is lower than in the project | It may write them there as their project role (writer instead of reader) until a newer machine syncs. No one gets a key they didn't have |
| of an owner or admin, when a team changes | Nothing: it can't apply teams. Another machine that runs the project does |
| belongs to someone limited | Works, but as a service machine does: on a branch whose environment they can't read it stops, rather than giving development |
| accepts a team's code | Refused, and the inviter is told that Portal there needs updating |

A team's page and the project's People tab name the machines that run the project on such a version ("older portal", as in §4.10).

#### Commands

`portal team …` stays about the project you're in. The new commands are `portal teams …`, about teams: `portal teams` lists them, and every command that acts on a team takes its name first, so `portal team remove sara` (out of this project) and `portal teams remove design sara` (out of the team) don't look alike. Joining is the same command for both kinds of code, `portal team accept <code>`, since the person who gets a code shouldn't need to know which kind it is.

| Command | Does |
|---|---|
| `portal teams` / `show <team>` | Your teams; one team's people, projects, environments, and what isn't done yet |
| `portal teams create <name>` / `rename <team> <name>` / `delete <team>` | |
| `portal teams invite <team>` | A code to send |
| `portal teams remove <team> <person>` / `role <team> <person> admin\|member` | |
| `portal teams give <team> [project] [--role reader] [--env staging]` / `take <team> [project]` | The project you're in, unless you name one |
| `portal teams let-in <person>` | Back into this project, after being taken out of it by hand (its owner only) |

#### Not in this version

- Service machines in a team: they're invited to projects (§4.9).
- Handing a team to another owner, or leaving one by yourself (a team admin takes you out).
- Asking for a team. `portal team ask` asks for a project.

#### As built in T3

- **The records are as designed**, with no change to the relay: a team is a vault of its own, the project says what a team gets. Every sync of a machine that runs a project compares the two and the keys people hold, and does what's missing (PROTOCOL §5.9, *Applying*).
- **A change is applied at once** by the machine that makes it, to every project it runs, and the command or dialog says which projects and environments are on a new key, which keys the person could read, and what isn't done yet. A team admin who runs none of the team's projects can take someone out; until a machine that does comes on, the team's page says *"Not done yet: Lin can still read it: waiting for Mo"*.
- **The Teams screen** (it was *Team*) lists your teams; people across projects, service machines and restricted environments are tabs beside them, and requests to join stay on top. With no team it says what one is, with *Create team* and *Join with a code*. A team's page has its people, its projects and environments, open invites, and *Invite*. Someone with no Portal account can join from the first screen of the app.
- **Giving a project** says in one sentence what the team will read and what it won't, development included, and that whoever runs the team decides who that is.
- **A project's People tab** says under each name which team they came through and how far they read, lists those *kept out* with *Let back in*, and gives a team access. Raising someone limited to admin, or to a role by name, asks first in the app: by name, they read every open environment. `portal team role` doesn't ask.
- **A limited person** sees the other environments' names, locked: "your team's access doesn't include it". `portal run --env production` is refused; a checkout on a branch mapped there gets development.
- **A restricted environment** lets a team's people in only from a machine that can read it. Taking someone out from a machine that can't read it, or only follows there, says *"Sara can still read production, which this machine can't read"* until one that can has done it.
- **Checked by attacking it.** A review before the release tried to get keys, roles and values it shouldn't, with an honest relay and a hostile one. What it found is fixed, and each attempt is a test (`attack_*_test.go`): a copied vault ID, a team admin naming themselves or a wrong owner, a project admin making admins, a false receipt, an account that doesn't exist, a teammate's machine claimed as one's own, and changes cut short.
- Tests: `TestTeamGivesItsProjects`, `TestTeamJoinWithNoAccount`, `TestTeamLimitedToEnvironments` (the other environments' entries can't be decrypted, and the relay refuses them), `TestOverlappingTeams`, `TestDirectAccessOutlivesTeam`, `TestKeptOutOfProject`, `TestKeptOutOfEnvironment`, `TestTeamCantWidenItself`, `TestInterruptedTeamChange` (stopped at every write in turn, then finished), `TestUnreachableProjectStaysPending`, `TestConcurrentTeamAdmins`, `TestOlderClientWrites`, `TestInviteCountsOnEveryMachine`, `TestChosenSharedProject`, `TestTeamsAPI`, `TestCLITeams`. Tried by hand with an alpha.9 build as a project admin: it couldn't change a limited person's role, opening production to everyone didn't let them in, and taking them out kept them out.

---

## 5. What changes in code

| Area | Change |
|---|---|
| `envfile` | Render effective file from layers; split an edited effective file back into layer edits (a key goes to the layer it already lives in, otherwise to the default layer for the project) |
| `engine` | Personal vault per account; layer-aware pull and push; per-key conflict state (`FileState.Conflict` becomes a set of keys with their held values); R5 rules in `merge`; `keep`, `unkeep`, `share`, `undo` |
| `home` | Checkout origin (added vs filled) for R2; device role in config |
| `vaultlog` / `vault` | `member-add`, `member-remove`, `role` ops; grant rule widened to member chains; role check on `put` |
| `pairing` | Invite and accept on top of the existing CPace session |
| `daemon` | Followers never block; R6 hold-and-undo for large edits; requests to join |
| LocalAPI and app | Share sheet, kept keys, team screen, three-way resolve, activity feed with undo |
| `PROTOCOL.md` | New log ops, grant rule, personal vault |

---

## 6. Order of work

| # | Milestone | Done when |
|---|---|---|
| **S1** | Solo rules: R1 roles, R2 worktree hold, R3 per-key conflicts, R5 auto-settle | A VPS never freezes on a conflict; an agent's edit in a worktree stays there until pushed (end-to-end test with two source machines and one follower) |
| **S2** ✓ | Layers: machine values, `keep` / `unkeep`, three-way resolve, `undo`, activity feed (personal layer moved to T1) | Two laptops run the same project on different `PORT`s with no conflict (`TestTwoMachinesTwoPorts`, with live daemons) |
| **E1** ✓ (E1a, E1b, E1c) | Environments (§4.10): per-environment vaults, branch → environment mapping, the daemon switching values when the branch changes. Takes over restricted files (§4.6): production is its own vault, and who reads it is that vault's access list and members. Built as E1a (core), E1b (restriction and teams), E1c (app) | A worktree on `main` gets production values and a feature branch gets development ones, with no command run; a writer who isn't let into production can't read it |
| **A1** ✓ | Admin-set policy in each project's signed access record: readers, followers, who settles conflicts (§4.8). The app shows and edits it | A follower set from the laptop takes effect on the VPS, and the VPS can't undo it (`TestFollowerSetFromTheLaptop`, with live daemons) |
| **T1** ✓ | Teams core: members, roles, invite/accept, share, personal layer on team projects, attribution, remove + rotate | Two accounts share a project; a writer's edit reaches the other only after `share`; removing the member rotates the key (`TestTeamShareAndRemove`; `TestTeamOfTwoAccounts`, with live daemons) |
| **T2** ✓ | Team work after T1 (§4.9): conflicts when sharing and the override notice (§4.5), more admins, invite from the app, ask-for-access, service devices, the Team screen in the app. Restricted files moved to E1 | A share that meets a teammate's newer value asks *mine or theirs* key by key; a CI runner joins as a team-owned reader and is removed with a new key (`TestShareClash`, `TestServiceMachine`, `TestAdmins`, `TestAskForAccess`) |
| **T3** ✓ | Teams that span projects (§4.11): a name, people and projects; one invite for all of them, now and later; access limited to chosen environments; the Teams screen and `portal teams` | Someone invited once gets a project the team is given afterwards; limited to staging, they can't decrypt production; taken out, they lose all of it and each project has a new key (`TestTeamGivesItsProjects`, `TestTeamLimitedToEnvironments`, `TestCLITeams`) |

S1 is independent of the layer work and fixes the worst problem today (frozen agent boxes), so it goes first.

---

## 7. Decisions to make

Taken 2026-12-14: 1–4 as recommended. 5: personal and team are both free for now; plans and payments come later, so T1 doesn't wait for billing or an OIDC gate. A teammate still needs an account on the relay: the invite should admit them, so nobody hands out the registration token.

1. **Team edits: explicit share (recommended) or automatic?** Automatic is more magic but lets one person's typo reach everyone. Recommended: explicit share, with the *n keys not shared* nudge.
2. **Should VPSs default to follower?** Recommended: yes. A machine joined from `install.sh` is a follower unless `--source` is passed.
3. **Should teammates be able to read personal values?** Recommended: no (personal vault). The cost is one more vault per account.
4. **Is "edit wins over delete" right for you?** The alternative is always asking.
5. **Pricing line:** solo free, teams paid? This decides whether T1 needs the hosted relay's billing and OIDC gate first.
