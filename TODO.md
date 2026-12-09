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

- **Provider:** the install's connection (its key file) read from the configuration or the
  environment, not the state, as the major providers do: a refresh then needs no path of the
  machine that last applied, and a key could stay in the operator's directory (`SSH_KEY_FILE` is
  `~/…` alone until then).

## Stowage additions

- **Release discovery from the registry alone** (asked of Stowage: `resolve --json` giving the
  release's changelog, `resolve … latest`, a signed list of the releases after a version in its
  scheme's order, no project needed). Unblocks `stowage-deploy releases <product>` (what is newer
  than the pin), `stowage-deploy changelog <product> [<version>] [--to V]` (default: the pin to
  the latest) and `release` printing the changelog from the current pin before it pins.

## Must

- **One deployment on several clouds**: a cloud per unit, not per deployment, so one deployment
  runs one product on vSphere (ESX) and another on Scaleway, their handoffs wired as today. To
  settle: the stack names a unit's cloud and location (the deployment's as the default); `.env`
  holds the keys of every cloud a stack names, their clashing names (`STATE_BUCKET`, the S3
  store's keys) told apart; one store for the whole deployment (its states, records, backups and
  sealed files), whichever cloud holds it; the record's `cloud` and `location` moved per unit,
  with the record's format raised and an older record read; `PROVIDER`'s check per unit; `remove`,
  `restore`, `backup`, `rekey` and `adopt` across clouds; a box reaching another cloud's box for a
  handoff (`SSH_SOURCES`, `PUBLIC_ADDRESS` per cloud).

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
- **Disconnected sites**: `stowage mirror export`/`import` carries the release with its package;
  the provider mirror filled from a file the vendor gives; documented in the guide.
- **Costs left behind**: `remove` aborts the unit's unfinished disk uploads; `doctor` lists
  anything billable no state holds.
- **The provider from the registry** through `oci_mirror`, with integrity from the roots' lock
  hashes.
- `terraform-stowage-vm`: libvirt and further nested modules when a product needs them.
