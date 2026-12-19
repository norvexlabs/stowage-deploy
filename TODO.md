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

- **The demo GIF** (`docs/img/demo.gif`) shows `release`, now `pin`: `docs/demo/record.sh` records
  it again on a throwaway TrueNAS VM (a live run, asked first).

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

## Later

- **A box's restore checked** (Stowage 0.74.0): a backup carries a seal, which a box made from the
  old one's `secrets export` proves it by. `restoreBox` always passes `--unrecorded`, which still
  refuses a backup that differs from a seal it can read, but loads one whose seal is missing or
  not the box's: `restore` would run without it first and, refused for want of a proof (an
  older release's backup or export), ask before it passes `--unrecorded`.

- **`doctor`: the DNS token's scope**, once stowage-deploy holds a DNS token (none today).

- **Disconnected sites**: `stowage mirror export`/`import` carries the release with its package;
  the provider mirror filled from a file the vendor gives; documented in the guide.
- **Costs left behind**: `remove` aborts the unit's unfinished disk uploads; `doctor` lists
  anything billable no state holds.
- **The provider from the registry** through `oci_mirror`, with integrity from the roots' lock
  hashes.
- `terraform-stowage-vm`: libvirt and further nested modules when a product needs them.
