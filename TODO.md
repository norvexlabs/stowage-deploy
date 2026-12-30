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
- **A key kept in the operator's directory** (`SSH_KEY_FILE` is `~/…` alone): terraform-provider-stowage
  0.24.0 reads the key from the environment, every run gives it there, and terraform-stowage-vm 0.11.0
  leaves `private_key_file` out; what is left is that module reading the key's `.pub` at each plan (a
  public key given as such), then no supported root writing the path to its state.

- **The demo GIF** (`docs/img/demo.gif`) shows `release`, now `pin`: `docs/demo/record.sh` records
  it again on a throwaway TrueNAS VM (a live run, asked first).

## Later

- **`doctor`: the DNS token's scope**, once stowage-deploy holds a DNS token (none today).

- **Disconnected sites**: `stowage mirror export`/`import` carries the release with its package;
  the provider mirror filled from a file the vendor gives; documented in the guide.
- **Costs left behind**: `remove` aborts the unit's unfinished disk uploads; `doctor` lists
  anything billable no state holds.
- **The provider from the registry** through `oci_mirror`, with integrity from the roots' lock
  hashes.
- `terraform-stowage-vm`: libvirt and further nested modules when a product needs them.
- **Another set for a restore whose box refused its backup**: the way on is `remove`, then `create
  --from-set` (docs/operations.md, "A backup nothing proves"), which loses the reserved addresses.
  `restore --set <another set>` could replace that restore, as after "not as itself", once the refusal is
  recorded.
