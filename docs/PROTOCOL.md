# Portal Protocol v1: keys, device chain, vaults

Status: M1 draft, 2026-12-10. Implemented in `internal/crypto`, `internal/devicechain`, `internal/vault`, `internal/keystore`.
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
2. `granter_id ∈ active` in its verified ChainState, and `sig` verifies.
3. `epoch ≥` the highest epoch it has already accepted for this vault. This blocks key rollback.
4. The sealed box opens with `grant_aad`.

Without rule 2, a malicious relay could seal a key it knows to a device, and the device would then encrypt new secrets to the relay.

### 5.2 File envelope

```
file_aad   = enc("portal/v1/file", vault_id, epoch, path, version)
ciphertext = AEAD-box(VaultKey[epoch], plaintext, file_aad)
```

Binding `path` and `version` into the AAD means the relay can't swap one file's ciphertext for another's or replay an old version as a new one. The sync log (M2/M3) also signs each entry with the author device's key.

### 5.3 Rotation and revocation

When a device is revoked (chain §4), every vault it could read moves to `epoch + 1` with a fresh VaultKey. New grants go only to devices still active, and the current file versions are re-encrypted. Old epochs stay readable to remaining devices for history. The UI must prompt the user to rotate the **actual secrets**, because the revoked device has already seen them.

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

## 7. Deliberately not in v1

- **Post-quantum hybrid** (X25519 + ML-KEM-768) for sealed boxes. The version byte leaves room for it, and it's the top candidate for v2 given how long-lived secrets are.
- **Cross-account vault sharing** (teams). Grants will gain a signed team-membership proof.
- **Recovery kit** (M7).
- **Signed sync-log entries** (M2/M3).
