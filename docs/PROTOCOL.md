# Portal Protocol v1: keys, device chain, vaults

Status: M2 draft, 2026-12-10. Implemented in `internal/crypto`, `internal/devicechain`, `internal/vault`, `internal/vaultlog`, `internal/keystore`, `internal/relay`, `internal/engine`.
Golden vectors: `internal/crypto/testdata/vectors.json`. Any other implementation (Rust, TypeScript) must reproduce them byte for byte.

**Security goal:** a relay that is fully compromised (database, code, TLS) can delay or withhold data, but it can **not** read secrets, add a device, swap a vault key, or roll a client back to an older device list or key without being detected.

---

## 1. Conventions

- `H(x)` = SHA-256.
- `||` = concatenation. `u64(n)` = 8-byte big-endian. `u32(n)` = 4-byte big-endian.
- **Canonical encoding** `enc(a, b, …)`: each byte-string or text field is `u32(len) || bytes`, and each integer is `u64(n)`. Field order is fixed by this spec. No maps, no optional fields: absent values are encoded as empty strings.
- **IDs** are rendered as lowercase RFC 4648 base32 without padding.
- **Domain separation:** every hash, signature and key derivation is labelled with a `portal/v1/…` string, so a value from one context is never valid in another.
- **Signatures:** `Sign(sk, ctx, m) = Ed25519(sk, "portal/v1/sig" || 0x00 || ctx || 0x00 || m)`.
- **Randomness:** all keys, nonces and IDs come from the OS CSPRNG (`crypto/rand`).

## 2. Primitives

| Purpose | Algorithm |
|---|---|
| Signatures | Ed25519 (RFC 8032) |
| Key agreement | X25519 (RFC 7748) |
| KDF | HKDF-SHA-256 (RFC 5869) |
| AEAD | XChaCha20-Poly1305 (24-byte random nonces) |
| Hash | SHA-256 |

### 2.1 AEAD envelope

```
box = 0x01 || nonce[24] || XChaCha20-Poly1305(key, nonce, plaintext, aad)
```

The leading byte is the format version. Decryption rejects any other version.

### 2.2 Sealed box (encrypt to a device)

To seal `m` to a recipient X25519 public key `R` with associated data `aad`:

```
e, E      = fresh X25519 key pair
shared    = X25519(e, R)                       (reject all-zero output)
k         = HKDF-SHA-256(ikm=shared, salt=E || R, info="portal/v1/seal", L=32)
sealed    = 0x01 || E[32] || AEAD-box(k, m, aad)   (nonce inside the box)
```

The recipient recomputes `shared = X25519(r, E)` and derives `k` the same way. Because `R` is in the salt, a sealed box can't be redirected to another key.

## 3. Devices

Each device holds:
- an Ed25519 signing key pair `(sk_sign, pk_sign)`
- an X25519 box key pair `(sk_box, pk_box)`

```
DeviceID      = base32( H("portal/v1/device-id" || pk_sign || pk_box)[0:16] )      (26 chars)
DevicePublic  = { id, name, pk_sign, pk_box }
enc_device(d) = enc(d.id, d.name, d.pk_sign, d.pk_box)
```

Implementations must reject a `DevicePublic` whose `id` doesn't match its keys. `name` (e.g. `hetzner-agents-1`) is signed metadata and has no security meaning.

### 3.1 Recovery kit

A recovery kit is a device that lives on paper. Its keys come from a random 32-byte secret:

```
seed_sign = HKDF-Expand(secret, "portal/v1/recovery/sign", 32)    → Ed25519 seed
sk_box    = HKDF-Expand(secret, "portal/v1/recovery/box", 32)     → X25519 private key
name      = "recovery-kit"
check     = H("portal/v1/recovery/check" || secret)[0:2]
key       = base32(secret || check), uppercase, in groups of 5      (11 groups)
```

The kit is added to the chain (§4) and granted every vault (§5.1) like any machine, so it can do what a machine can: approve a new device. That is all recovery is. `portal recover` derives the kit's keys, verifies the chain against the account ID printed on the kit, adds the new machine and grants it every vault. Nothing about recovery is special to the relay.

- The name `recovery-kit` is reserved: clients refuse it for real machines, and show such devices as a kit rather than a machine. The name is signed into the chain, so the relay can't relabel a device.
- Readers accept `0`/`1`/`8` for `O`/`I`/`B`, any case and any separators. The checksum catches most typos before any network call.
- Making a new kit revokes the old one (§5.3), since the old paper may be anywhere.

## 4. Device chain

An account's devices form an append-only, hash-linked, signed chain. The relay stores and serves it but cannot forge it.

### 4.1 Link

```
Link = { seq, prev[32], op, subject, signer_id, issued_at, sig }

op ∈ { "genesis", "add", "revoke" }
subject   = DevicePublic   for genesis / add
          = { id } only     for revoke (other fields empty)

body      = enc("portal/v1/link", 1, seq, prev, op, enc_device(subject), signer_id, issued_at)
sig       = Sign(sk_sign(signer), "link", body)
link_hash = H("portal/v1/link-hash" || body || u32(len(sig)) || sig)
```

`issued_at` (Unix seconds) is informational only. Ordering comes from `seq` and `prev`.

### 4.2 Account ID

```
AccountID = base32( link_hash(genesis) )
```

The client **pins** the AccountID at login, and the recovery kit (M7) prints it. Every later chain must start from this exact genesis.

### 4.3 Verification

Given a list of links and a pinned AccountID, a verifier processes the links in order and keeps `active` (the set of active devices) and `ever` (every ID ever added). It rejects the whole chain if any rule fails:

1. Link 0 has `op = genesis`, `seq = 0`, `prev = 0^32`, `signer_id = subject.id`, a valid self-signature, and `AccountID` equal to the pinned value.
2. Every later link has `seq = previous.seq + 1` and `prev = link_hash(previous)`. No genesis appears after link 0.
3. `signer_id ∈ active` at the time of the link, and `sig` verifies under that device's `pk_sign`.
4. `add`: the subject's id matches its keys, and `subject.id ∉ ever`. A revoked device can never come back under the same keys.
5. `revoke`: `subject.id ∈ active`, and it is not the last active device.

The result is a **ChainState**: `{ account_id, seq, head = link_hash(last), active }`.

### 4.4 Rollback and fork protection

The client persists its last accepted `(seq, head)`. A newly fetched chain is accepted only if:
- it verifies under §4.3, and
- its link at the stored `seq` has `link_hash = head`, meaning it extends what the client already trusts.

A shorter chain is a **rollback** and is rejected. A chain that diverges at or before the stored head is a **fork** and is rejected. Both are surfaced to the user as a security event, not silently retried.

## 5. Vaults

A vault is a project's encrypted file set.

```
VaultID   = base32(random 16 bytes)
epoch     = u64, starting at 1, incremented on every key rotation
VaultKey  = random 32 bytes (one per epoch)
```

### 5.1 Grants (giving a device the vault key)

```
grant_aad = enc("portal/v1/grant", vault_id, epoch, recipient_id)
sealed    = Seal(recipient.pk_box, VaultKey, grant_aad)
grant_msg = enc("portal/v1/grant-sig", vault_id, epoch, recipient_id, H(sealed), granter_id)
sig       = Sign(sk_sign(granter), "grant", grant_msg)

Grant = { vault_id, epoch, recipient_id, sealed, granter_id, sig }
```

A device opens a grant only if all of these hold:
1. `recipient_id` is its own DeviceID.
2. `granter_id` was added to its verified chain, or (a shared vault, §5.7) to the chain of the vault's owner, and `sig` verifies under that device's key. If the granter has since been revoked, at chain seq `r`, the grant counts only for an epoch that began at a chain seq before `r` (the seq of the vault's first entry, or of the epoch's `rotate`). A key handed out before a revocation stays valid; one handed out after it does not.
3. `epoch ≥` the highest epoch it has already accepted for this vault. This blocks key rollback.
4. The sealed box opens with `grant_aad`.

Without rule 2, a malicious relay could seal a key it knows to a device, and the device would then encrypt new secrets to the relay. Rule 2 has to allow revoked granters for older epochs: otherwise revoking a machine would lock out every machine it ever approved.

A new device is granted every epoch's key, not just the current one, so it can read history.

### 5.2 File envelope

```
payload    = enc("portal/v1/payload", path, content)
file_aad   = enc("portal/v1/file", vault_id, epoch, version)
ciphertext = AEAD-box(VaultKey[epoch], payload, file_aad)
```

`version` is the sequence number of the log entry that carries the file (§5.4).

- The **path is encrypted**. The relay never learns file names such as `.env.production` or `terraform/prod.tfvars`. It does see sizes, timing and edit lineage (`base_version`).
- Binding `vault_id`, `epoch` and `version` into the AAD means the relay can't move a ciphertext to another vault, epoch or log position.

Paths are relative and slash-separated. They are non-empty, at most 512 bytes, and contain no NUL, no `\`, no leading `/`, and no `.`, `..` or empty segment.

### 5.3 Rotation and revocation

When a device is revoked (chain §4), every vault moves to `epoch + 1` with a fresh VaultKey. The `rotate` entry (§5.4) carries the new epoch's grants, one per device that still holds the vault (§5.5, access list) and is still active, so claiming the epoch and handing out its key are one atomic append: two devices racing to rotate can't leave two keys for one epoch. The loser sees the winner's rotate and uses its key.

- Removing one device from one vault (`portal access remove`) is the same rotation, without a revocation: the new epoch's grants leave that device out.
- Any device holding the vault rotates it when it sees a revocation newer than the vault's current epoch, so a vault the revoking device couldn't read is still rotated by the next device that can.
- Current file versions are **not** re-encrypted. The revoked device has already read them, and their old ciphertexts stay on the relay for history; re-encrypting would hide nothing. New writes use the new key.
- Old epochs stay readable to remaining devices for history.
- The UI must prompt the user to rotate the **actual secrets** (the Stripe key, the database password), because the revoked device has already seen them. Clients list, per project, the keys it could read.

### 5.4 Vault log

Each vault is an append-only, hash-linked log of signed entries. The relay orders and stores them. It cannot forge, alter, reorder or drop an entry from the middle without detection. It *can* withhold the newest entries, or show two devices different tails; head receipts (§5.6) let devices catch both.

```
Entry = { vault_id, seq, prev[32], chain_seq, epoch, op, base_version,
          ciphertext, author_id, issued_at, sig }

op ∈ { "put", "delete", "rotate" }

body       = enc("portal/v1/entry", 1, vault_id, seq, prev, chain_seq, epoch, op,
                 base_version, H(ciphertext), author_id, issued_at)
sig        = Sign(sk_sign(author), "entry", body)
entry_hash = H("portal/v1/entry-hash" || body || u32(len(sig)) || sig)
```

- `chain_seq` is the device-chain head the author had verified when writing. Honest clients always write their current head.
- `base_version` is the `seq` of the entry for the same file that this write was based on, or 0 for a new file. It drives merges and has no security role.
- `put` and `delete` carry a §5.2 ciphertext. A delete's content is empty, so its path stays hidden too.
- `rotate` announces epoch `n+1`. Its ciphertext is not encrypted: it is `{"grants": [Grant…]}`, the new epoch's grants (§5.1, §5.3). Grants are sealed and signed on their own, and each must name the entry's vault and epoch and the entry's author as granter.

A verifier holding a verified ChainState checks each entry against the previous one (or against nothing, for `seq = 1`):

1. `seq = previous.seq + 1`, starting at 1. `prev = entry_hash(previous)`, or `0^32` for the first entry.
2. `previous.chain_seq ≤ chain_seq ≤` the verifier's chain head.
3. `author_id` was active at `chain_seq`: added at or before it, and not revoked at or before it. `sig` verifies under that device's key.
4. **Epochs.** The first entry has epoch 1 and is not a `rotate`. A `rotate` has `epoch = previous.epoch + 1`, `base_version = 0` and a non-empty ciphertext (its grants). `put` and `delete` keep `previous.epoch` and carry a non-empty ciphertext.

**Revocation.** After revoking device D at chain seq `r`, an honest device appends a `rotate` with `chain_seq ≥ r` (§5.3). Rule 2 then forces every later entry to `chain_seq ≥ r`, and rule 3 rejects D's signatures from that point on. Until that rotate lands, D can still write. That is the same window in which it still holds the key.

### 5.5 Reserved paths

Paths under `.portal/` hold Portal's own metadata. Clients never write them to disk.

- `.portal/project.json` (`{"project_id": "github.com/acme/api"}`) is the vault's first entry. It is how every machine maps a checkout to its vault without the relay learning project names. `"deleted": true` marks a project removed from Portal: clients stop syncing it. `{"kind": "account"}` marks the account vault (below).
- `.portal/policy.json` (`{"followers": [id…], "settlers": [id…]}`) is the project's rules (SYNC-RULES §4.8, A1): which devices follow (receive but don't send on their own) and which may settle conflicts with their own value (empty: every device that isn't a follower). Clients replay its versions in log order. A version counts only if its author was not a follower under the version before it, or if it differs from that version only by making its author a follower (and so not a settler). Any other version is ignored by every client, its author's included; clients show it as an ignored change. A device that follows may not change the access list, rotate another device out or delete the project (honest clients refuse; the relay can't tell these entries apart).
- `.portal/machine/<device id>/<path>` holds that device's own values for an env file (SYNC-RULES R4). Only versions written by that device count.
- `.portal/members.json` (`{"owner_name": "Mo", "members": [{account, name, role}…]}`) lists the other accounts a vault is shared with (§5.7). Only versions written by the owner's devices count.
- `.portal/teams.json`, in a project's vault or an environment's, and `.portal/team.json`, in a team's, say which teams reach the project and what a team is (§5.9).
- `.portal/bases.json` (`{path: seq…}`), in a personal vault only (`{"kind": "personal", "shared": <vault id>}`), records which version of each shared file the personal copy is based on (§5.7).
- `.portal/environments.json` (`{"environments": [{name, vault, from}…], "branches": [{pattern, env}…], "mirrors": [{from, to, keys}…]}`), in a project's own vault only, lists the project's environments other than development, which branches get which (§5.8), and the mirrors: files every checkout writes again at another path, all of `from` or only `keys` (names or `*` globs), from what it has on disk. Versions count only if written by an account that runs the project, from a device that isn't a follower.
- `.portal/access.json` (`{"devices": [id…]}`) is the vault's access list: the devices that hold its current key. The relay serves each device only its own grants, so this is how a device knows whom to seal the next epoch to. The newest of the access list and the last `rotate`'s grants is authoritative. A device added to the chain after it was written is counted in (builds before access lists granted every vault to every new device), so approving a device for some vaults only rewrites the access list of every other vault the approver holds.
- `.portal/trust.json` (`{"accounts": {account: name}, "projects": {vault: {owner, via}}}`), in the account vault and in personal vaults only, tells the account's machines whose projects one of them accepted (§5.7).
- The **account vault** holds no files: its access list names the devices that get every new vault. A vault is created for this device, every recovery kit, and the account vault's holders. A device left out of it (approved for chosen vaults, or turned off) gets only the vaults it is given; it can't read the account vault, so it can't put itself back. Without an account vault, every device gets new vaults.

### 5.6 Head receipts

After every sync and every write, a device signs what it has verified. If its head hasn't moved, it re-signs the same receipt every 5 minutes or so, which is how other machines (and the app's "offline 3h") know it is still around:

```
receipt = { vault_id, device_id, seq, hash = H(entry[seq]), issued_at }
sig     = Sign(device, "portal/v1/receipt", enc("portal/v1/receipt", vault_id, device_id, seq, hash, issued_at))
```

From 0.1.0-alpha.7 a receipt also says which Portal the device runs, signed apart so that older clients still verify the receipt itself:

```
version     = the device's Portal version
version_sig = Sign(device, "portal/v1/receipt-version", enc("portal/v1/receipt-version", vault_id, device_id, seq, issued_at, version))
```

A device republishes its receipt as soon as its version differs from the one in its stored receipt. A receipt without a verified version comes from a device older than alpha.7; clients can tell only once they get some versioned receipts at all, since a relay from before alpha.7 drops the field when it serves receipts (it now serves them as stored).

The relay keeps the latest receipt per device and vault (`PUT`/`GET /v1/accounts/{a}/vaults/{v}/receipts`). It accepts only a device's own, correctly signed receipt, and never replaces one with a lower `seq` (an equal one is a heartbeat). Clients verify every receipt against the chain (active devices only) and compare it with their own verified log:

- **Fork.** A receipt with `seq ≤` the local head whose `hash` differs from the local entry at `seq` means the relay showed the two devices different histories. The vault is refused, as a security event.
- **Withholding.** A receipt with `seq >` the local head, still there after a refetch, means another device has verified entries the relay is not serving this one. The client warns and names that device.
- **Replay.** Each client remembers the highest `seq` it has seen per device. A relay that later serves an older receipt (to hide newer activity) is treated as withholding up to the remembered `seq`.
- **Rollback.** A client fetches the log from its own head entry, not after it, and checks that the relay still serves that entry with the same hash. A relay that has lost it (restored from an older backup, say) or shows another in its place gets `the relay has lost changes`, and the client stops syncing that vault instead of reporting it up to date. A write the relay refuses because its head is below the client's gets the same answer. Handing the relay back what it lost is not built yet.

What it can't catch: a relay that withholds the same entries from *every* device, or partitions devices so they never see each other's receipts. Both look like "nothing new happened". Out-of-band comparison is the backstop: the app's sync map shows each machine's verified head per project, so a partition shows up as machines that stay "behind".

### 5.7 Shared vaults (teams)

A vault belongs to the account that created it: its **owner**. The owner can share it with other accounts, its **members**, each an *admin*, a *writer* or a *reader* (SYNC-RULES §4). The owner and the admins **run** the vault.

**Whose chain.** Entries, grants and receipts are signed by devices of several accounts. A verifier holds a verified chain for each account that uses the vault: its own, the owner's, and each member's, fetched from the relay and verified from the account ID (§4.2), with the last verified head kept for rollback protection (§4.4). An entry's `chain_seq` is a position on its **author's own** chain, so rules 2 and 3 of §5.4 apply per account: `chain_seq` never goes below the last one that account wrote at, and the author must be active on its account's chain at that seq.

Nothing asks a device before an account adds it to its chain (§4), so a member could add a teammate's device to their own. A device that signed a link of a chain (its genesis included) is on that one. Otherwise it counts as on the chain of the first of the vault's accounts that has it: the owner, then the members in the list's order.

**Whose vault.** Vault IDs are random, so the relay refuses to create one that another account has. A client doesn't rely on that: the owner it found when it first opened a vault, or that the invite named, stands, whatever the relay lists or a team says later. A listing of the same ID under another account is ignored, and so is an invite to it. Of an ID it doesn't know yet, its own account's listing comes first.

**Who may write what.** Clients replay `.portal/members.json` in log order and, at each entry:
- An entry by an account that is neither the owner nor a member makes the log invalid. The first entry must be by the owner's devices, and every `rotate` by the devices of an account that runs the vault; the relay refuses others too.
- A member's `put` or `delete` counts only if the member is a writer or an admin, and never for reserved paths, except the member's devices' own `.portal/machine/…` values and what an admin may write below. Any other entry is kept in the log but changes nothing for anyone; clients don't show it. A record that doesn't count is never written again under a new key either: the one in force is.
- The owner's devices change the rules (`policy.json`), the access list, the member list and the project record. An admin's devices change the rules, and the member list as long as the version keeps the same admins and owner name; any other version of the owner's records by an admin counts only if it is byte-identical to the current one (a re-seal under a new key). So only the owner makes or unmakes admins, on every client, whatever the relay allows.

**Grants.** A grant the relay serves counts only if its granter is on the recipient's own chain or the owner's (§5.1 rule 2). So a member's device hands the vault to that member's own new devices, and the owner's devices to anyone's. A grant served from an admin's device is **provisional**: the key is used to read, but it counts only once a `rotate` for that epoch carries a grant to this device; otherwise the client drops it. A `rotate`'s grants, by the owner's devices, reach every active device of the owner's access list and of every member. The rotate also carries `"chains": {account: seq}`, the head of each account's chain the rotating device had verified: the epoch's start on each chain, for §5.1 rule 2 and for spotting a revocation since (any account's revocation means the owner's devices rotate).

- The relay takes at most 256 grants at a time; clients send more in several requests.
- **The first key** a member gets comes from the owner's devices, or from the admin who invited them by name (*Vouched owner*, below). Any other admin's device that rotates the vault leaves out a member who holds no key yet, and the owner's next sync gives them one. In an environment's vault any admin the project names may (§5.8).
- An account in the member list that the relay doesn't know, or won't show, gets nothing and holds nothing up: the others are added and removed, and the key changes, without it.

**Vouched owner.** A teammate an admin invites learns the owner's account from the invite (§8.3), on the admin's word: until it has applied a member list, it treats the admin's member list as the owner's would be, and accepts the owner's re-seals of records it joined too late to have read. Once a member list from the owner applies, only the rules above count. A client that meets a grant or entry from an account it doesn't know yet fetches the vault's members from the relay and the chains of those it shares a vault with, then verifies again.

**Every machine.** An invite is accepted on one machine, and that machine's word is enough for the account's others. It writes the accounts it trusts (the owner, and an admin who vouched for one) and the vaults it joined to `.portal/trust.json` in the account vault, making that vault if there is none, and each joined vault's own entry to the personal copy of it. A machine that reads the account vault takes over all of it. One given chosen vaults only can't read the account vault: it finds the entry in the personal copy, and trusts that owner for that vault alone. Both vaults are the account's own, so nobody else can write there, and the relay can only withhold the record, which leaves a vault refused. The record only grows. A machine that met a vault from an account it doesn't trust opens it again after the others.

**Joining reads from now.** When a member joins, the running account's device (owner or admin) rotates the vault, grants the new epoch to the member's devices, writes the member list, and writes every current file and record again under the new key, machine values excepted. The member's devices hold no key before that epoch. They link the earlier entries by hash without verifying or reading them: the first entry they can read is a `rotate` signed by the owner whose `prev` fixes everything before it. A member reads the project from the day they joined, not its history. Until they have applied a list they know only the owner (and the admin who vouched for them, below), so the list they go by has to be from the owner's devices or the account that began the epoch they start at. If another admin's device wrote the first one, that device's list and what it wrote after it count for nothing to them: an owner's device that sees this writes the list again, then everything current after it. An environment's vault needs no such care, since its project names every admin (§5.8).

**Removing.** The owner's device writes the member list without them, takes them off the relay's list, and rotates the vault to the remaining devices. Like a revocation (§5.3), it hides nothing they already read; clients list the keys they could read.

**Personal copies.** Each account keeps its own copy of a shared vault's files in a vault only its devices read: kind `"personal"`, `"shared": <vault id>`. Its checkouts sync with that copy, so an edit reaches the account's machines at once. A device brings the copy up to date by merging each newer shared version into it, key by key, against the version named in `.portal/bases.json` (on a clash the copy keeps its value), and moves its own machine values there the first time. Each clash, and each key a machine keeps whose kept value now differs from a newly shared one, is recorded in the copy's `.portal/clashes.json` (`[{path, key, seq, machine}]`, `seq` the shared entry that changed it) before the new bases, until it's settled or the values match. *Share* writes the copy's values for chosen keys into the shared file. Once a vault has had a member list, its checkouts stay on the personal copy.

**On the relay.** The relay keeps, per vault, the member accounts and the admins among them (`PUT …/members`, by the owner's devices or an admin's, who may not change the admins). It serves a vault's routes, under `/v1/accounts/{owner}/vaults/{v}/…`, to devices of the owner and of members, and `404` to anyone else. It lets an account read the chain of any account it shares a vault with, lists a member's shared vaults with their `owner`, and sends `log` events to members' devices.

### 5.8 Environments

A project's own vault is its **development** environment. Each other environment is a vault of its own, with its own key, access list, rules and log; its first entry is `.portal/project.json` with `{"kind": "environment", "project_id", "env": <name>, "of": <project vault id>}`. The project's vault lists the environments in `.portal/environments.json` (§5.5).

- A client trusts an environment vault only as the list names it: the list's `vault` for that name must be a vault whose own record says the same `env` and `of`. A vault that claims to be an environment of a project whose list doesn't name it is not used.
- Environment vaults are not projects: clients don't list them as projects, and clients from before environments ignore them, as they ignore any vault with a `kind`.
- **Choosing.** A checkout uses the environment its pin names, else the first branch rule whose pattern matches its branch (a pattern is a branch name, or a glob in which `*` matches any characters, `/` included), else development. If the device can't read that environment's current key, or isn't in its access list, the checkout uses development.
- **Access.** A new environment is granted to the project's access list (a restricted one, to the creating device and the recovery kits), with the project's rules. Giving a device the project, or taking it away, does the same to each open environment the giver holds. Revoking a device rotates every vault it held, environments included (§5.3).
- **Members.** On a shared project an environment vault has its own `.portal/members.json` (§5.7), owned by the project's owner, and counted by the same rules. Its members are the project's for an open environment, and for a restricted one (`"restricted": true` in `environments.json`) the project's admins and the members granted, each at most at their project role. `"since"` in its entry is the head of the environment's log when it was restricted: a member list from before that grants no one, so restricting it can stop halfway and still be finished by another device. A service member (`"service": true`) with `"envs": [names]` in the project's list reads development and those environments only. Owner and admin clients rewrite each environment's list, its relay members and its key whenever the project's list or `environments.json` changes.
- **Vouching.** Until an environment vault's own member list is in force for a device (it read from a later epoch), the project's admins, as the project's member list names them, count as running it, like a vouched inviter (§5.7). A client opens the project before its environments for this; a vault that fails to verify is opened again after the others.

### 5.9 Teams that span projects

§5.7 shares one vault with a list of accounts. A **team** is a named list of accounts that can be given many projects. It adds two records and no relay call; the relay sees one more vault.

**The team's vault.** A team is a vault of its own: its first entry is `.portal/project.json` with `{"kind": "team"}`, it belongs to the account that made it, and it holds no files. Who is in it is its `.portal/members.json`, invites, removals and key changes included, by the rules of §5.7: the owner and the *admins* run the team, everyone else in it is listed as a *reader* (a plain member, who writes nothing that counts). It has one record of its own:

```
.portal/team.json = {"name", "deleted", "projects": [{vault, owner, owner_name, project}…]}
```

Versions count from the devices of an account that runs the team; only the owner's may set `deleted`. `projects` is the team's word to its people, not a grant: for each vault it says which account owns it. A device in the team trusts **that account for that vault only** (§5.7 trusts an inviter's account for any vault it owns), and only until it has opened the vault: then it knows the owner itself. A record that names the wrong account can be put right until then, once the relay lists the vault under the right one. The team's word is never taken on who else runs a project: someone who runs the team but only reads the project could name themselves.

**The project's word.** What a team may read is written in the project, by those who run the project, so being in a team, or running it, never gives anyone more of a project than the project says:

```
.portal/teams.json = {"rev", "teams":  [{team, owner, name, role, limited, envs: [{name, vault}…], seen}…],
                             "people": [{account, name, direct, teams: [vault…], role, out, out_envs: [vault…]}…]}
```

- `teams` are the teams given access: the team's vault and owner, `role` (*writer* or *reader*; admins are made by name), and, when `limited`, the environments besides development. An environment is named by its vault too, so one made later with the same name is not covered. `seen` is the head of the team's log the list was last worked out from.
- `people` says how each account that came through a team is in `members.json`: `direct`, the role it was given by name (empty: none), `teams`, the teams it came through, and `role`, the highest of them, which is what `members.json` should say. `out` marks someone taken out of the project by hand while a team still gives it: they stay out. `out_envs` is the same for single environments. An account in `members.json` that `people` doesn't name was given access by name.
- An environment's vault has its own `.portal/teams.json`, `people` only, once a team brings someone into it while it is restricted: there `direct` is the role they were granted by name.
- **Which versions count.** The author's account must run the vault, the device must not be a follower, and `rev` must be higher than that of the version in force (or the same with the same bytes: a re-seal), and at most the entry's `seq`. From an admin's device, a version that makes anyone an admin, or takes an admin out, doesn't count, and a team's `role` is never more than *writer*: the owner's devices carry out what the record says, so it may not say more than its author could do. So a client from before teams, which re-seals the last version *it* counted when someone joins, can't bring an older one back. `members.json` stays the only record of who may write and who gets keys (§5.7): clients from before teams enforce the result without knowing why.

**Applying.** A device applies teams to a project if its account runs the project and the device isn't a follower there. For each team it can read, it takes the team's owner and members as they stand; for a team it can't read, the people recorded as having come through it stay as they are. It then works out each account's role (the highest of the direct one and every team's), writes `teams.json`, then `members.json`, sets the relay's list, rotates, and re-seals for anyone new (§5.7). The result depends only on the logs, so two devices that apply the same change write the same thing and the second finds nothing to do; every write names the head it was decided on, and a device that loses that race decides again. It doesn't apply a team whose log, as the relay serves it, is older than `seen`, or than a device that runs the team has seen (§5.6); a plain member's receipt doesn't hold it up, or they could keep their own removal from being applied. A write that turns out not to count (this device follows in that environment, say) is not tried again.

- **Who lets people in.** Only the project owner's devices add someone who comes through a team, once the team's `projects` names the project and its owner: the joining device knows no one else it could take the first key from. So the owner has to be in the team. An admin of the project can give it to a team, and the owner's next sync lets its people in. Any device that runs the project takes people out: removals never wait.
- **Out of reach.** A device that can't read an environment, or follows there, can't take anyone out of it. It compares whom the relay serves the environment to with who should read it, and says who is left instead of reporting the change as done.
- **Interrupted work** shows in the logs themselves, so there is no journal. The list says who should be in. The accounts sealed to by the last `rotate` are those that hold the key: an account in the one and not the other means a rotation is still due. A current file or record last written before the epoch some member started at means a re-seal is due. The relay's list is compared with the signed one. Each is finished by whichever device that runs the vault sees it first.
- **Environments.** A member's environments follow the same rule per environment: the highest role among the direct one and the teams that reach that environment. So a reader of the project whose team writes staging is a writer in staging and development, and still a reader in production.

**Limited members.** The project's vault is its development environment and holds the list of environments, the branch rules and the rules of the project, so everyone in a project reads development. A team's access can be limited to *development and* chosen environments: for the others its people are not in the environment's member list, are not on the relay's list for it, and are never sealed its key. In `members.json` someone limited is written `{"service": true, "person": true, "envs": ["development", …]}`: clients from before teams apply `service` and `envs` as they do for a service machine (§5.8), which keeps them out of the other environments; newer ones read `person` (or the account's entry in `teams.json`, if an older client dropped the field) and treat them as a person.

**Deleting** a team writes `deleted`; its member list stays, so devices that apply it can read that it's gone, take it off their projects and remove the people who came through it.

## 6. Local key storage

A device's private keys are stored as one versioned blob:

```
device_secret = enc("portal/v1/device-secret", seed_sign[32], sk_box[32], name)
```

| Platform | Store |
|---|---|
| macOS | Keychain, service `dev.portal`, account `device` |
| Linux desktop | Secret Service (GNOME Keyring / KWallet) |
| Headless Linux (VPS) | File `~/.config/portal/device.key`, mode `0600`, in a `0700` directory, written atomically. Reads are **refused** if the file or directory is readable by group or others. |

## 7. Relay API (v1)

The relay is a dumb, verifying store. Clients never trust what it says: they re-verify the chain (§4), grants (§5.1) and log (§5.4) themselves. The relay also verifies everything it accepts, so garbage and forgeries are rejected at the door rather than discovered later.

### 7.1 Request authentication

Every request except account creation is signed by an active device:

```
Portal-Account:   <account_id>
Portal-Device:    <device_id>
Portal-Timestamp: <unix seconds>
Portal-Nonce:     <base32, 16 random bytes>
Portal-Signature: <base64 std>

msg = enc("portal/v1/request", method, request_uri, timestamp, nonce, H(body),
          account_id, device_id)
sig = Sign(sk_sign(device), "request", msg)
```

The relay rejects a request in any of these cases:
- the device isn't active in the account's chain
- the timestamp is more than 5 minutes from the relay's clock
- the nonce has been seen within the window
- the signature doesn't verify

A refusal says which it is (§7.2). Only `removed` means the device is no longer on the account. A request can also arrive late, when a laptop slept between signing and sending it, or twice, when a broken connection made the HTTP library repeat it. So a client signs a `stale` request again once, and a `replayed` read; it never repeats a `replayed` write, which may have been done. If the new request is `stale` too, the machine's clock is wrong.

`request_uri` is the path plus query string exactly as sent. Clients refuse plain `http://` unless the host is loopback.

### 7.2 Endpoints

All bodies are JSON. Byte fields are base64 (std). `{a}` is the account ID and `{v}` the vault ID.

| Method & path | Auth | Purpose |
|---|---|---|
| `POST /v1/accounts` | registration policy | Create an account from `{genesis}`. The relay verifies the self-signed genesis. |
| `GET /v1/accounts/{a}/chain` | device | All links. |
| `POST /v1/accounts/{a}/chain` | device | Append `{link}`. Must be `head + 1` and verify. `409` with `{head}` otherwise. |
| `GET /v1/accounts/{a}/vaults` | device | `[{vault_id, head}]`. |
| `POST /v1/accounts/{a}/vaults` | device | Create `{vault_id}`. `409` if any account has one with that ID. |
| `PUT /v1/accounts/{a}/vaults/{v}/grants` | device | Store `{grants:[…]}`. Each grant is signature-checked against the chain. |
| `GET /v1/accounts/{a}/vaults/{v}/grants` | device | Grants addressed to the calling device. |
| `POST /v1/accounts/{a}/vaults/{v}/log` | device | Append `{entry}`. Must be `head + 1`, verify (§5.4), and be authored by the caller. `409` with `{head}` otherwise. |
| `GET /v1/accounts/{a}/vaults/{v}/log?after=N&limit=M` | device | Entries with `seq > N`, oldest first. |
| `PUT /v1/accounts/{a}/vaults/{v}/members` | owner's or admin's device | `{accounts:[…], admins:[…]}`: the other accounts that may use the vault, and those that run it (§5.7). Admins must be members; an admin's device may not change `admins`. |
| `GET /v1/accounts/{a}/vaults/{v}/members` | owner's or member's device | The same lists. |
| `POST /v1/accounts/{a}/tickets` | device | A one-time invite ticket, `{ticket}` (§8.3). At most 20 unused per account; each lasts an hour. |
| `POST /v1/accounts/{a}/inbox` | device of an account that shares a vault with `{a}` | `{items:[{device, data}]}`: messages for `{a}`'s devices (§8.4). `404` from anyone else. |
| `GET /v1/accounts/{a}/inbox` | device of `{a}` | `{items:[{id, from, data}]}` addressed to the calling device. |
| `DELETE /v1/accounts/{a}/inbox/{id}` | device of `{a}` | Drop one. |
| `GET /v1/accounts/{a}/events` | device | WebSocket. The server sends `{"type":"chain","seq":n}`, `{"type":"log","vault_id":v,"seq":n}` and `{"type":"inbox"}`. Clients then pull. Pushes are hints, never data. |
| `GET /healthz` | none | Liveness. |

**Shared vaults.** In vault routes `{a}` is the vault's owner; devices of member accounts may use them too (§5.7). `GET …/chain` serves any account that shares a vault with the caller's. `GET /v1/accounts/{a}/vaults` lists shared vaults as well, each with its `owner`.

**Registration policy.** A self-hosted relay needs `Authorization: Bearer <registration token>`, unless it was started with `--open-registration`. An invite ticket (`Bearer inv_…`, §8.3) admits one account instead, and is used up by it. The hosted relay will gate this step behind OIDC (GitHub) login. OIDC proves who is paying. It never grants access to data.

**Limits.**
- Request bodies: 8 MiB. A log ciphertext: 4 MiB. An inbox message: 16 KiB; at most 200 waiting per account, each kept 7 days.
- Clock skew: 5 minutes.
- Errors are `{"error": "<code>", "message": "…"}` with codes `unauthorized`, `forbidden`, `not_found`, `conflict`, `invalid`, `too_large`. A refused signed request (§7.1) is a `401` with `removed` (the account or the device isn't active), `stale` (timestamp), `replayed` (nonce) or `unauthorized` (anything else). Relays from before 0.1.0-alpha.9 answer `unauthorized` to all of these, with the reason only in `message`.

## 8. Pairing

Pairing adds a machine to an account with a code like `7-guitar-ocean`, shown on the new machine and typed on a trusted one. It replaces copying device cards (`portal device add`, still available as a fallback).

- The **nameplate** (`7`, 1–999) is a public slot on the relay.
- The **two words**, from a fixed 256-word list, are a one-time password: 16 bits.

The relay carries every message but can't test guesses offline. Each guess costs it a live, visible, failed pairing: 1 in 65,536 per attempt. Each code is valid for one session, which expires after 10 minutes.

### 8.1 Handshake

The PAKE is **CPace over ristretto255** (`filippo.io/cpace`, based on draft-haase-cpace-01). It is pre-standard and pinned. Replacing it with RFC CPace is tracked, and it is in scope for the external crypto review.

```
session  = 16 random bytes, chosen by the joiner
context  = CPace(idA = "portal joiner", idB = "portal approver",
                 ad  = enc("portal/v1/pair", session))
password = "<word1>-<word2>"

joiner   → relay : a1 = msgA                    (opens the session, gets the nameplate)
approver → relay : b1 = msgB || confirm         (after typing the code)
joiner   → relay : a2 = AEAD(k_joiner,   Request, enc(label, "a2", session))
approver → relay : b2 = AEAD(k_approver, Reply,   enc(label, "b2", session))

K                    = CPace output
confirm, k_joiner,
k_approver           = HKDF-Expand(K, "portal/v1/pair/{confirm,joiner,approver}", 32)
```

- The nameplate is not in the context: the joiner learns it from the relay only after sending `a1`. It is a routing slot. The random `session` is what binds both sides; a relay that hands the approver a different session gets a failed pairing.
- The joiner checks `confirm` in constant time before sending anything. With the wrong words, it reveals nothing.
- The approver learns the joiner is genuine when `a2` decrypts.
- `Request` = the device's public identity, hostname, OS/arch and mode (`files` or `inject`). It is authenticated by the words, so the approver can trust what it displays.
- `Reply` = approved or not, plus the **account ID**, the number of projects granted, and optionally the **mode** the approver chose (`files` or `inject`), which overrides the one the joiner asked for. The joiner pins that account ID, so the relay can't steer it to another account.
- On approval, the approver signs the device onto the chain (§4) and grants it every vault (§5.1), or only the ones the person picked, **before** sending `b2`.
- The joiner then verifies the chain from the pinned account, and checks that it is on it.

### 8.2 Relay mailbox

Pairing sessions live in relay memory. They are unauthenticated: the joiner has no account yet.

| Method & path | Purpose |
|---|---|
| `POST /v1/pairings` | `{session, a1}` → `{nameplate, token}`. Opens a session and assigns a free nameplate. |
| `POST /v1/pairings/{nameplate}/claim` | → `{session, a1, token, peer_ip}`. Only the first claim succeeds. |
| `PUT /v1/pairings/{nameplate}/{slot}` | Writes `a2` (joiner token) or `b1`/`b2` (approver token). Each slot is written once. |
| `GET /v1/pairings/{nameplate}/{slot}?wait=25` | Long-poll read by the other side's token. `204` if nothing arrived yet. |

**Limits.**
- 10-minute TTL per session, at most 999 active sessions (one per nameplate), 10 new sessions per IP per 10 minutes. Behind a reverse proxy, the relay runs with `--trust-proxy` and takes the IP from the last address in `X-Forwarded-For`, the one the proxy added. Without the flag it ignores the header, which anyone could forge.
- 16 KiB per slot.

A hostile relay or third party can only **deny** a pairing. Examples: claiming the slot first, or writing garbage. Both show up as a failed pairing, never as a wrong device joining. `peer_ip` is the joiner's address as the relay saw it. It is shown to the approver but labelled as relay-reported.

### 8.3 Team invites

Inviting another account to a shared vault (§5.7) uses the same mailbox and handshake the other way round: the inviter's device (the owner's or an admin's) opens the session and shows the code (the joiner's side), and the teammate types it (the approver's side).

- `a2` carries the **Invite**: `{"kind": "portal-team-invite", account, name, owner, owner_name, project, vault, role, service, ticket}`: the inviter's account ID and name; when the inviter is an admin, the owner's account ID and name, which the teammate trusts on the inviter's word (§5.7, vouched owner); the project and vault, the role offered, whether it's for a **service machine** (a team-owned reader that only injects, which must accept with a new account), and a one-time ticket from the relay.
- `b2` carries the **answer**: `{"kind": "portal-team-invite", accepted, account, name}`, the teammate's account ID and name.
- Each side pins the other's account ID from a message only the holder of the code could have sealed: the teammate trusts vaults owned by that account as projects it accepted; the owner fetches the teammate's chain and verifies it from that ID. A relay can't swap either account.
- A teammate with no account creates one with the ticket (`Authorization: Bearer inv_…`), so nobody hands out the relay's registration token. A ticket admits one account and lasts an hour.
- `kind` keeps a pairing request and an invite from being read as each other.
- On acceptance the inviter's device sets the relay's member list, then rotates the vault as in §5.7. Until that lands the teammate waits.
- An invite to a **team** (§5.9) has `"kind": "portal-team-join"`, with `team`, the team's name, and `projects`, what it can reach now (`[{project, role, envs}…]`, for the teammate to see), in place of `project` and `role`; `vault` is the team's. The answer has the same kind. A client from before teams answers that this isn't an invite it knows, and neither side changes anything.

### 8.4 Inbox: asking for access

An account asks the accounts it shares a vault with for a project it doesn't have (SYNC-RULES §4.9). The relay carries the messages and can read none of them.

- A message is `{kind, from, device, to, at, project, name, …}`: `kind` is `portal-access-request` or `portal-access-answer`; an answer adds `accepted`, and, if accepted, `vault`, `owner`, `owner_name` and `role`. It is signed by the sending device (`sig = sign("portal/v1/inbox", msg)`, §2) and sealed to each active device of the recipient's chain with `aad = "portal/v1/inbox\0" + device_id`, one item per device.
- A receiver opens it only if `from` matches the account the relay says sent it, `to` is its own account, `at` is within 7 days (and no more than 5 minutes ahead), and the signer is an active device on the sender's verified chain.
- A request counts only for a project the receiving account runs, and a request from an account already in it is dropped. Approving adds the asker like an invite (§5.7) and then answers; the asker uses an answer only for a project it asked for, and shows the approver and the owner before trusting the owner's account for that vault. A decline carries nothing but `accepted: false`.
- The relay takes messages only between accounts that share a vault (owner and member, or two members of one vault), so a stranger can't write to anyone's inbox.

## 9. Deliberately not in v1

- **Post-quantum hybrid** (X25519 + ML-KEM-768) for sealed boxes. The version byte leaves room for it, and it's the top candidate for v2 given how long-lived secrets are.
- **Complete freshness.** Head receipts (§5.6) catch forks and withholding between devices that share receipts. A relay that withholds from every device at once, or partitions them, is not detected in-band.
