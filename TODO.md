# TODO

Pending features, in order, and what is blocked outside the repository. A finding is never listed
here (CLAUDE.md); a done item is deleted.

## Blocked outside the repository

- **Proven on a cloud.** Every command runs for real on a test deployment (TrueNAS SCALE, then
  Scaleway for reserved IPv4/IPv6 kept through `-replace`, the security group, the published and
  registered images), each live step asked first; until then the README says "not yet proven on a
  cloud". Needs a product whose release ships its OpenTofu package.
- **Provider:** `ctl_path` guaranteed to be this machine's after a refresh (or given by a data
  source), as the live run shows.

## Stowage additions

None pending.

## A first start, smooth

1. **`stowage-deploy init <product> --from P --key release.pub`**: the first `release`; `.env`
   written with every key it needs (the tool's, the cloud's, each the descriptor's `env` names),
   each with its meaning, secrets left empty; a default stack; never over an existing file.
2. **A default stack in the product's package**: the descriptor may declare `stacks:`, which
   `init` writes.
3. **`stowage-deploy doctor`**, before anything is made, says each failure and its fix: tools and
   versions (`stowage`, `tofu`), `.env` complete, the registry and buckets reachable (conditional
   writes for the state lock), DNS token scope, this machine within `SSH_SOURCES`, the age
   identity opens the sealed files, the release key's fingerprint. `create` runs it first.
4. **A minimum `stowage`** named by each release of stowage-deploy, an older one refused naming
   the fix.
5. **An operator's guide** (`docs/guide.md`): first steps, daily backups from cron, disaster
   recovery (`restore`, `bootstrap`, what to keep offline), upgrades, disconnected sites.

## Later

- **Adding or removing an age recipient**: a command seals the operator archive and the backup
  identity again for the new `AGE_RECIPIENTS`.
- **Rotating `STATE_PASSPHRASE`**: `STATE_PASSPHRASE_OLD` in `.env` adds a second key provider
  and method (`pbkdf2.state_old`, `aes_gcm.state_old`) as the `fallback` of `state` and `plan` in
  `TF_ENCRYPTION`, so a state written with the old passphrase opens and is written again with the
  new one at its next apply; a command applies each unit once, then the old key is dropped.
- **Disconnected sites**: `stowage mirror export`/`import` carries the release with its package;
  the provider mirror filled from a file the vendor gives; documented in the guide.
- **Costs left behind**: `remove` aborts the unit's unfinished disk uploads; `doctor` lists
  anything billable no state holds.
- **The provider from the registry** through `oci_mirror`, with integrity from the roots' lock
  hashes.
- `terraform-stowage-vm`: libvirt and further nested modules when a product needs them.
