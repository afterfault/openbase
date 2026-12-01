# Encryption at rest

Everything OpenBase keeps in blob storage is encrypted under a key that
belongs to one project: saved contexts (browser profiles and cookies),
recordings and screencast frames, console, network and CDP logs, screenshots
and other artifacts, downloads, extensions, and function sources and bundles.
A copy of the blob directory, a disk image or a backup of it reveals nothing
without the keys, and one project's key opens nothing of another's.

## How it works

- **Data keys.** Each project has its own data encryption key: 32 random
  bytes, created the first time the project stores something. Objects are
  sealed with AES-256-GCM in 64 KiB chunks, under a key derived from the data
  key for that project, the key version and the object's own id. A chunk
  cannot be moved to another object, reordered or cut off, and a whole
  object copied over another id, or into another project's storage, does not
  open.
- **Key-encryption keys.** A data key is never stored as it is. It is stored
  wrapped by a key-encryption key, with the project and the key version bound
  in as associated data, so a wrapped key copied to another project does not
  open. The key-encryption key is either the installation's local key,
  derived from `OPENBASE_SECRET_KEY`, or the project's own key in HashiCorp
  Vault's transit engine. The provider shape (encrypt and decrypt with
  associated data) is the one AWS KMS, Google Cloud KMS and Vault transit
  share.
- **In memory.** An unwrapped data key stays in the control plane's memory
  for at most five minutes. Every use checks that the wrapped key still
  exists, so a destroyed key stops working at once on every replica.
- **An object stored for no project** is sealed under an installation key
  derived from `OPENBASE_SECRET_KEY` and the object's id.
- **Objects that are not sealed** are refused: a project's request that
  needs one answers `424`. Objects written before encryption at rest have no
  seal; when upgrading an installation that has them, set
  `OPENBASE_ALLOW_UNSEALED_BLOBS=true` ([configuration](configuration.md))
  until they have aged out under `OPENBASE_RETENTION_DAYS`. Each unsealed
  object served is logged.
- **Database rows** (project and session settings, metadata, API key hashes)
  are not encrypted by OpenBase. Use the database's own encryption at rest.

## Deleting a project destroys its keys

`DELETE /v1/x/admin/projects/{id}` ([admin API](admin-api.md)) removes the
project's data keys in the same transaction that marks the project as being
deleted, before any of its objects are removed. From then on, no copy of the
project's data can be opened with the installation's keys: not the blob
storage, not a snapshot of it, not an object restored from a backup.

A database backup taken before the deletion still holds the wrapped keys.
With the local provider, that backup together with `OPENBASE_SECRET_KEY` can
unwrap them, so expire database backups on the schedule your deletion
promise needs. With a Vault key, destroying or revoking the key in Vault makes
every copy unreadable, backups included.

## A project's own Vault key

A project can move its data keys to a transit key in its own Vault. OpenBase
then has to ask that Vault for every data key it unwraps, and the customer
can cut access at any time.

```sh
# In Vault: a transit key and a token that can use it
vault secrets enable transit
vault write -f transit/keys/openbase
vault policy write openbase - <<'EOF'
path "transit/encrypt/openbase" { capabilities = ["update"] }
path "transit/decrypt/openbase" { capabilities = ["update"] }
EOF
vault token create -policy=openbase -period=768h

# In OpenBase, with the project's API key
curl -X PUT http://127.0.0.1:8080/v1/x/encryption -H "X-BB-API-Key: $KEY" \
  -H 'Content-Type: application/json' \
  -d '{"provider":"vault","vault":{"address":"https://vault.example.com","keyName":"openbase","token":"'"$VAULT_TOKEN"'"}}'
```

- The key must be an AEAD transit key: `aes256-gcm96` (Vault's default),
  `aes128-gcm96` or `chacha20-poly1305`.
- `mount` is the transit engine's path, `transit` by default; `namespace`
  is the Vault Enterprise namespace, if any.
- Before anything changes, OpenBase wraps and unwraps a test value with the
  new key. A key or token that does not work is refused (`424`) and the
  project keeps its current key. Then every existing data key version is
  rewrapped under the new key; stored objects are not rewritten.
- The token is stored encrypted and is never returned. Renew it in Vault, or
  send the setting again with a new token.
- The address must be `https`. Vault on a private address needs the operator
  to allow its range with `OPENBASE_KMS_ALLOW`
  ([configuration](configuration.md)); loopback, link-local and metadata
  addresses are refused otherwise, and so are redirects.

**Revoking access.** When Vault refuses (token revoked, key deleted or
disabled, policy removed), the project's stored data can no longer be read or
written: requests that need it answer `424` with the reason, within five
minutes of the revocation. Restoring access in Vault brings the data back.
Other projects are not affected.

## API

All three take the project's API key.

| Request | Result |
| --- | --- |
| `GET /v1/x/encryption` | `{provider, keyId, vault?, keys: [{version, keyId, createdAt}]}`. `vault` shows `address`, `mount`, `keyName` and `namespace`, never the token. |
| `PUT /v1/x/encryption` `{"provider":"vault","vault":{address, keyName, token, mount?, namespace?}}` | Moves the data keys to the project's Vault key. `400` for a missing or malformed field, `424` when Vault refuses the test. |
| `PUT /v1/x/encryption` `{"provider":"local"}` | Moves the data keys back to the installation's local key (Vault must still answer, to unwrap them). |
| `POST /v1/x/encryption/rotate` | Adds a data key version and returns `{version}`. New objects are sealed under it; older versions stay readable. |

A change that races another one for the same project answers `409`; send it
again.

## What it protects against

| Threat | Result |
| --- | --- |
| A copy of the blob storage, a stolen disk or a leaked bucket | Unreadable without the database and the key-encryption key. |
| A deleted project's data, in storage or a storage backup | Unreadable: its keys are gone. |
| One project's stored object served under another project | Fails to open: keys and objects are bound to their project. |
| A stored object copied over another object's id, in the same project or another | Fails to open: each object's key is bound to its id. |
| An unencrypted object planted in blob storage | Refused, unless `OPENBASE_ALLOW_UNSEALED_BLOBS` is on. |
| A customer who wants to cut off access | With a Vault key: revoke it, and the data cannot be read within five minutes. |
| Someone who controls the running control plane, or holds both the database and `OPENBASE_SECRET_KEY` | Not covered: the control plane must be able to read the data to serve it. With a Vault key, they also need that Vault's consent. |

See the [security model](security-model.md) for the rest of the picture.
