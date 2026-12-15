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

- **The stack's IPv6 on an overlay box**: Stowage 0.67.0 (`vm seed --stack-ipv6`), provider 0.20.0
  (`stowage_vm_seed.stack_ipv6`) and the module 0.7.0 (`stack_ipv6`) turn on IPv6 on a box's
  stack apart from its link, so the front serves a client over a mesh VPN by its own IPv6
  address. An operator-file setting would pass it to the module for such boxes (on Scaleway,
  `ipv6 = false` with `stack_ipv6 = true`); the module refuses a change after a box is made.

- **`doctor`: the DNS token's scope**, once stowage-deploy holds a DNS token (none today).

- **Adding or removing an age recipient**: a command seals the operator archive and the backup
  identity again for the new `AGE_RECIPIENTS`.
- **Disconnected sites**: `stowage mirror export`/`import` carries the release with its package;
  the provider mirror filled from a file the vendor gives; documented in the guide.
- **Costs left behind**: `remove` aborts the unit's unfinished disk uploads; `doctor` lists
  anything billable no state holds.
- **The provider from the registry** through `oci_mirror`, with integrity from the roots' lock
  hashes.
- `terraform-stowage-vm`: libvirt and further nested modules when a product needs them.
