# TODO

Pending features, in order, and what is blocked outside the repository. A finding is never listed
here (CLAUDE.md); a done item is deleted.

## Blocked outside the repository

- **Proven on a cloud.** Every command runs for real on a test deployment (TrueNAS SCALE, then
  Scaleway for reserved IPv4/IPv6 kept through `-replace`, the security group, the published and
  registered images), each live step asked first; until then the README says what was
  not run. Needs a product whose release ships its OpenTofu package.
- **One deployment on two real clouds**: the guide's example (one component on vSphere, one on
  Scaleway, one store) made, checked, backed up, upgraded, stopped, restored and removed, each live step
  asked first. Until then the README, the guide and operations.md say it is not proven. Needs a vCenter,
  a Scaleway account, and two products (or one) with a root on each.
- **Provider:** `ctl_path` guaranteed to be this machine's after a refresh (or given by a data
  source), as the live run shows.

- **Provider:** the install's connection (its key file) read from the configuration or the
  environment, not the state, as the major providers do: a refresh then needs no path of the
  machine that last applied, and a key could stay in the operator's directory (`SSH_KEY_FILE` is
  `~/…` alone until then).

- **The demo GIF** (`docs/img/demo.gif`) shows `release`, now `pin`: `docs/demo/record.sh` records
  it again on a throwaway TrueNAS VM (a live run, asked first).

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
