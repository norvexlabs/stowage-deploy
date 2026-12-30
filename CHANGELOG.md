# Changelog

Releases of stowage-deploy. The top entry is the version the build carries; it is dated when it is
released (a pushed `v*` tag publishes it).

## [0.13.0] - 2026-12-30

### Added

- Every OpenTofu run of a unit is given `SSH_KEY_FILE` as `STOWAGE_PRIVATE_KEY_FILE`, which
  terraform-provider-stowage 0.24.0 and later read: a root may leave its installs' `private_key_file`
  out, and its state then keeps no path of the operator's machine. `stop` and `start` accept the plan
  that takes the path out. One set in the shell is never passed on.

## [0.12.0] - 2026-12-30

### Changed

- **A box's backup is checked as it is restored.** `restore` and `create --from-set` no longer tell
  the box to load a backup whatever its proof: a box made from a secrets export proves its backup by
  the seal Stowage 0.74.0 and later stores in it. A backup nothing proves (taken by an older release,
  or with an older export) is asked about, before any box is made or replaced, and restored unchecked
  on a yes; `--unrecorded` answers yes. `--yes` does not: a script restoring such a set adds
  `--unrecorded`, or is refused before anything changes. A backup whose seal was made with another key is
  found only once its box is made: it is asked about then. One that differs from its seal is refused.

## [0.11.0] - 2026-12-29

### Breaking

Before the upgrade: finish any `remove` stopped half-way with the version that began it. Then upgrade
every operator's machine that shares the store, before one of them changes a deployment.

- **The store has keys of its own**, the same whatever `PROVIDER`. A Scaleway `.env` adds
  `STATE_S3_ENDPOINT` (`https://s3.nl-ams.scw.cloud`, the bucket's region's), `STATE_S3_REGION`
  (`nl-ams`: the default, `us-east-1`, is not Scaleway's), `STATE_ACCESS_KEY` and `STATE_SECRET_KEY`
  (the values of `SCW_ACCESS_KEY` and `SCW_SECRET_KEY`, or a key with rights on the bucket alone);
  without them every command that reads the store is refused, naming them. No object moves. TrueNAS and
  vSphere `.env` files have these keys already.
- **A deployment's record is written in format 4**, by the next command that changes the deployment;
  formats 2 and 3 are still read. An earlier stowage-deploy then refuses the record with "upgrade
  stowage-deploy", and with it `list` and every `--all`. Backup sets keep their formats.
- **The operator's AWS files and `AWS_*` variables are not read** by OpenTofu. A registry reached by a
  Docker credential helper that reads them needs `REGISTRY_PULL_USER` and `REGISTRY_PULL_PASSWORD`.
- **A unit recorded as applied whose state is not in the store is refused** by every command but `tf`,
  naming the state: put it back, or put an empty file there to say it is lost. A `remove` stopped
  half-way before the upgrade left such units: an empty file at each lets it end.
- **A relative `STOWAGE_DEPLOY_HOME` with `STATE_STORE=local`** kept the states in the cache, apart from
  the records. Move each back before any command: from
  `<cache>/work/<copy>/<root>/<that relative directory>/.state/…` to the same path under
  `<home>/.state/`.
- `create --location` is refused when no unit takes it: it is for new units on `PROVIDER`'s cloud that
  the stack gives no location.
- A descriptor whose `env` names a key beginning with `SSH_SOURCES_` or `PUBLIC_ADDRESS_` is refused, a
  release already deployed included: they are one per cloud now. Before the upgrade, move such a
  deployment to a release that names the key otherwise, or remove it.
- A `STATE_PREFIX` with an empty component, `.` or `..` (`../x`, `a//b`) is refused.

### Added

- **One deployment on several clouds**: a stack's unit names its `cloud` and `location`, so one component
  runs on premise and another at a cloud, wired and joined by their kits through the operator's
  machine, in one deployment and one store. The guide shows one whole. Not proven on two real clouds
  yet.
- A stack that says another place than the one a unit was made in is refused, naming both: a unit stays
  where it is made. "To make a unit again" (docs/stack.md) is how to move one.
- `init --cloud vsphere,scaleway` writes the keys of each cloud; the first is `PROVIDER`.
- `SSH_SOURCES_<CLOUD>` and `PUBLIC_ADDRESS_<CLOUD>` (`SSH_SOURCES_SCALEWAY`, …): the SSH sources of one
  cloud's boxes, and this machine's address as they see it, in place of the plain keys. Without the
  first, a cloud's boxes admit `SSH_SOURCES`, an on-premise range included, and a `!` line says so.
- `list` and `show` say which cloud and location each unit is in when they differ.
- Each archive has a build provenance attestation on GitHub, which names the commit and the workflow
  run that built it: `gh attestation verify`, as SECURITY.md says.

### Changed

- `PROVIDER` is the cloud of a new unit whose stack names none. A deployment made before runs on the
  cloud it was made on, whatever `PROVIDER` is now.
- A command asks for the keys of the clouds it changes something on, and no other: `list`, `show`,
  `check`, `ssh`, `backup`, `rekey`, `recipients` and `bootstrap` need no cloud's key. One `rekey --all`
  takes the deployments of every cloud.
- What a run needs (each cloud, location, root and key, the products' own keys included) is checked
  before it makes, changes or records anything; it could stop half-way for a later unit's.
- `stop`, `start` and `credentials` refuse a deployment with a unit never made whole before they change
  its first unit, no longer after.
- Every key `.env` lacks for the tool, the cloud and the store is named at once.
- A unit a stopped `create` or `add` never made whole takes the location the stack or `--location` now
  gives, while nothing of it is made.
- `doctor` checks the keys, the SSH sources and the releases on every cloud a deployment uses, warns of
  what a cloud only a stack names lacks, and says which cloud each check is for, and why. `pin`
  mirrors the providers of every cloud the product may run on here.
- `init` writes the store's keys in a section of their own, for every cloud.
- The refusal of a changed `stack_ipv6` prints no `remove` and `add` commands any more, which destroyed
  boxes and could then fail: it names "To make a unit again" (docs/stack.md).
- `init` leaves `PUBLIC_ADDRESS` to fill for TrueNAS and vSphere, whose boxes do not see the public
  address a `lookup` gives.

### Fixed

- `add` ignored `--location`, `--stack`, `--with` and `--from-set`: it takes the first, and refuses the
  three others, which are `create`'s.
- A `restore` after `SSH_SOURCES` changed in `.env`, before a `reconfigure`, was refused half-way, at its
  first unit whose firewall it would change, and could not be taken up.
- `stop` and `start` after an `adopt` give back the SSH sources it gave: they were not recorded.
- A box two units of its deployment could issue the same kit was given the last one's: the first in the
  stack's order gives it. The other one was recorded as having given it, so its `remove` was refused and
  `check` could fail on it; in such a record, one kit proven now passes `check`, and a `remove` of either
  unit warns.
- A shell's cloud and AWS variables never reach OpenTofu (`SCW_*`, `SCALEWAY_*`, `TRUENAS_*`,
  `VSPHERE_*`, `AWS_*`), nor does `~/.config/scw/config.yaml`: `SCW_API_URL` sent the `.env`'s Scaleway
  key to the address it named, and `AWS_SSE_CUSTOMER_KEY` or an AWS profile changed how states were
  read and written.
- The tool's own secrets a shell holds for `bootstrap` (`STATE_*`, `REGISTRY_PULL_PASSWORD`) reach no
  program stowage-deploy runs.
- `doctor` said this machine admitted when `PUBLIC_ADDRESS` is `none` or its lookup finds nothing: it
  says it was not checked.
- The refusal of a looked up address that private `SSH_SOURCES` do not admit said to add it to them: on
  a cloud on premise it names `PUBLIC_ADDRESS_<CLOUD>`, to set, first.
- `--help` lists `unlock` and `version`.
- The operator's OpenTofu CLI configuration (`~/.tofurc`) is never read, whatever the root's providers.
- A refused `STATE_S3_ENDPOINT` or `TRUENAS_ENDPOINT` written without its scheme
  (`<key>:<secret>@<host>`) was shown whole, its secret in it: it is now `(not a URL)`.
- An age identity put in `AGE_RECIPIENTS`, or in `AGE_IDENTITY_FILE` in place of its file's path, is
  refused without being shown; any other value of `AGE_RECIPIENTS` that is no public key is named by its
  place.
- `rekey --all` on a store listing no deployment (a `STATE_PREFIX` or a bucket mistyped) took
  `STATE_PASSPHRASE_OLD` out of `.env` and said the rotation was done: it is refused, naming the store
  read, and the old passphrase is kept.
- A unit whose state was missing from the store was planned again from nothing, beside the machines it
  runs, and a `remove` dropped it unsaid: both are refused (above).
- `bootstrap` takes a quoted `~/…` in `STATE_DIR` and `AGE_IDENTITY_FILE` as the home directory's, as do
  `STOWAGE_DEPLOY_HOME` and `STOWAGE_DEPLOY_CACHE`; it refuses a `STATE_PREFIX` no `.env` may hold; and
  it names the store it read when that holds no sealed files.

## [0.10.0] - 2026-12-26

### Added

- `RELEASE_PUBLIC_KEY_FILES` and `init --key` take a release workflow's identity (a JSON file) beside
  public keys: for a product that signs with its GitHub workflow and keeps no key. It needs Stowage
  0.76.0 or later; a `stowage` that cannot read one is refused before it is run on a release. A pin's
  `SIGNED_BY` then names the workflow.
- `workflow_identities: true` in a product's descriptor: its roots' provider (`terraform-provider-stowage`
  0.22.0 or later) takes a workflow's identity, and `release_public_key_files` holds the operator's. Other
  products' roots are given the public keys alone.
- `doctor` checks `deployed releases`: a release key still signs each release a deployment's units are at,
  so a key taken out too early is named before a run needs it.

### Changed

- A deployment's record and a backup set naming a release a workflow signed are written as format 3, which
  an earlier stowage-deploy refuses: upgrade stowage-deploy on every machine sharing the store before pinning
  such a release. Every other record stays format 2.
- `doctor` checks each box's installer of a pin too, at the revision pinned, with the keys its roots are
  given.

### Fixed

- `doctor` no longer refuses a pin whose recorded signer was taken out when another release key signs the
  same release.

## [0.9.2] - 2026-12-16

### Changed

- One rule decides plain or styled output, for standard output and standard error each on its
  own: styled only on a terminal, never with `ACCESSIBLE` set (non-empty) or `TERM=dumb`
  (accessible mode), never with `NO_COLOR` set, even empty. Plain output is unchanged but for a
  tab in a coloured word, kept as written (it was four spaces).
- With standard error plain, every question (an option's value, the slug `remove` and `restore`
  ask for, a plan's confirmation) is a plain line, written on the terminal itself when standard
  error is redirected; Ctrl-C, Ctrl-D, a hang-up or a termination there ends the command
  (`aborted`), never an empty answer or a "no", and gives the terminal its echo back after a
  secret. Forms are drawn on standard error.

### Fixed

- `list`, `show`, `templates`, `releases`, `changelog` and `check` styled their standard output
  whenever standard error was a terminal: piped or redirected, it now gets the plain text.

## [0.9.1] - 2026-12-16

### Changed

- `doctor` compares `AGE_RECIPIENTS` with the keys the store records its sealed objects sealed
  for: other keys fail its `recipients` check with the refusal a backup or seal would give (the
  keys added and missing, and `recipients` to run), before a command refuses it; a store made
  before 0.9.0, whose keys are not recorded, is noted: `recipients` would make a new backup
  identity on its first run.

## [0.9.0] - 2026-12-16

### Added

- `recipients` seals the backup identity and the operator's files again once `AGE_RECIPIENTS`
  changed. A key added keeps the backup identity, now opened by the operator added, every older
  set included. A key removed makes a new backup identity for the backups from here on; the one
  before is kept, sealed for the operators left, and `restore` gives each box the identity its
  backup was encrypted to. Each deployment whose boxes keep their own backups for other keys is
  named, with the `reconfigure` that moves them. A first run on a store made before this release
  makes a new backup identity, as it cannot tell an addition from a removal.
- `unlock operator` takes away the operator's lock, which `recipients` and each seal of the
  operator's files now hold.

### Changed

- The keys the sealed objects are sealed for are recorded in the store (by a new store's first
  backup identity, or by `recipients`). Once they are, a backup, `create`, `reconfigure`, `backup
  import` or a seal of the operator's files for other `AGE_RECIPIENTS` is refused, naming the keys
  it adds and lacks, until `recipients` runs; every operator takes the new `AGE_RECIPIENTS`, and
  this release (an older one restores no set encrypted to a retired identity).

## [0.8.0] - 2026-12-16

### Added

- A stack's unit takes `stack_ipv6: true` or `false`, given to its root: with a root on the VM
  module 0.7.0 or later, IPv6 on the boxes' stacks apart from their links, so a box reached over a
  mesh VPN serves its clients by their own IPv6 address (a release built by Stowage 0.67.0 or
  later). It is recorded before the unit is first planned (by `adopt`, once its apply went
  through) and given from the record from then on, a restore included. The stack saying otherwise
  later refuses every run of the deployment but `remove` before it plans, backs up or changes
  anything, naming the commands that make the boxes again; `remove` gives the recorded value and
  still removes it. A unit whose root does not take it is refused, as is an upgrade to such a root
  for a unit made with it.
- `stack_ipv6` joins the variables stowage-deploy gives: a product's `.env` key, option or a
  stack's wiring naming it is refused.

### Fixed

- `remove <slug> <unit>` of a unit another unit needs (wiring or `after`) is no longer refused
  forever once that other unit is a repeated one whose instances are all removed, and the
  refusal names the instances to remove first.

## [0.7.0] - 2026-12-15

### Security

- Each release is audited before it is published, as a Stowage project's release is: every
  binary keeps its symbol table and is refused when govulncheck finds a known vulnerable function
  linked in it. The binaries are a little larger.

## [0.6.0] - 2026-12-11

### Added

- `AGE_RECIPIENTS` holding classic age keys alone (`age1…`) is warned of, never refused, by
  `doctor` and once by each run that seals for them (`create`, `add`, `reconfigure`, `restore`,
  `remove`, `backup`, `upgrade`, `rekey`, `backup import`): what is sealed for them opens to a quantum
  computer later. Post-quantum keys (`age-keygen -pq`) go to a new store.

### Changed

- Stowage's machine interface of format 2 (Stowage 0.64.0) is read, as format 1 still is: a box
  running a release of either, and the `stowage` that resolves releases, are taken alike. Another
  format is refused, naming the upgrade of stowage-deploy.

### Security

- Built with Go 1.27.5 (net/http, HTTP/2, mime/multipart and encoding/json fixes GO-2026-7037,
  7038, 7039, 7049, 7051 and 7052) and golang.org/x/net 0.64.0.

## [0.5.1] - 2026-12-10

### Fixed

- TrueNAS: with `TRUENAS_INSECURE=true`, OpenTofu gets `TRUENAS_INSECURE_SKIP_VERIFY=1` too, so the
  VM module's stop before a destroy (terraform-stowage-vm 0.4.0) accepts the host's self-signed
  certificate on a `remove` or a restore. The shell's `TRUENAS_URL`, `TRUENAS_INSECURE_SKIP_VERIFY`
  and `TRUENAS_CA_CERT` no longer reach OpenTofu: the `.env` alone names the host and how its
  certificate is checked.
- A `remove` whose destroy would destroy a `terraform_data` or `null_resource` its root no longer
  declares is refused before any unit is lifted or destroyed, naming the way out: a destroy-time
  step it may hold (a VM's stop before its disks go, say) would not run.

## [0.5.0] - 2026-12-09

### Added

- `init <product> --from … --key …`: a new operator's directory in one step: the release key kept
  under `keys/`, the product's first release pinned (the channel's latest unless `--version`),
  `.env` written with every key the tool, the cloud and the product need, each under its meaning,
  and the stacks the product offers written under `stacks/`.
- `doctor`: every check before anything is made, each failure with its fix: `stowage` and
  OpenTofu, `.env` complete, each pin still signed by a release key (the keys' fingerprints shown),
  the store reachable and honouring conditional writes, this machine within `SSH_SOURCES`, the age
  identity opening what is sealed. `create` runs it first.
- `releases <product>`: what is newer than the pin on its channel, signed, a yanked one marked.
- `changelog <product> [<version>] [--to V]`: the changelog from the pin to the latest (or to V),
  or one version's; `pin` prints it before it moves the pin.
- A product's descriptor may offer stacks (`stacks:`) and explain its `.env` keys
  (`description:`), which `init` writes.
- The operator's guide (`docs/guide.md`): first steps, daily backups, disaster recovery, upgrades,
  disconnected sites.

### Changed

- `release` is renamed `pin`: it chooses the release a product's deployments are made and upgraded
  at, and writes `pins/<product>.env`.
- Stowage 0.62.0 or later is needed: a `stowage` whose `stowage capabilities` does not name
  `release-discovery` is refused before it is run, naming the release to install.

## [0.4.0] - 2026-12-09

### Fixed

- Another operator's machine can plan a deployment that one machine made: the SSH key's path and
  the disk directory reach the unit's state as `~/…`, never as the creating machine's absolute
  path, which another machine's refresh failed on (`ssh` could not load that machine's key). A
  state written before keeps the old path until `reconfigure` is run once from the machine that
  made the deployment; until then, `stop`, `start` and `remove` take the paths' updates along.

### Changed

- `SSH_KEY_FILE` is written `~/<path>`: a key relative to the operator's directory, absolute or
  under another user's home is refused at load, naming the `~/` form when the key already lies
  under the home directory (else: move the key and its `.pub` there), as is a `.pub` (naming the
  private key beside it), as is any with no home directory known (`HOME` unset).

## [0.3.0] - 2026-12-08

### Added

- A `vsphere` cloud (`PROVIDER=vsphere`): a unit's VM made through one vCenter, its location a
  datastore, its states in an S3-compatible store as on TrueNAS (or on this machine with
  `STATE_STORE=local`). vCenter's address, login, inventory (datacenter, ESXi host, optional
  cluster and folder), network, gateway and DNS come from `.env`; vCenter's address and password
  are redacted from every log, and the vsphere provider's other settings in the shell (a persisted
  session, a debug log) never reach OpenTofu. `stop` and `start` power a vSphere box through the
  VM module's power resource (terraform-stowage-vm 0.3.0 or later).

### Fixed

- `stop` and `start` run from another operator's machine, or after the provider's cache was
  emptied, are no longer refused: the plan's seed taking this machine's installer path is the one
  change besides the power they allow.

## [0.2.3] - 2026-12-07

- `remove` removes a unit whose box's install failed: its protection lift planned to make that
  install again (absent from the state, or held tainted), which failed the same way, so the remove
  never reached the destroy and the install had to be taken out of the state by hand. The lift
  now applies protection changes alone: the whole plan when it does nothing else, else only what
  it lifts (`-target`) with the updates in place that plan holds, nothing when that is none; the
  rest is the destroy's. A plan that would destroy or replace a protected object (a deposed one
  included), or a targeted one that would create, replace, destroy or forget anything, is refused
  before anything of that unit is applied (units lifted before it stay lifted, the error naming
  them), naming its fix: `stowage-deploy tf … untaint` for a tainted one, `tf … apply -target`
  of what a targeted lift needs, else `tf … state rm`, which forgets it (what it made is deleted
  by hand).
- `tf` gives `plan`, `apply` and the other commands that read variables what an ordinary run
  gives the unit, the kits its record names taken included: without them, a box a kit made
  planned reserved, its install destroyed (an apply refused by its protection).
- A protection is a `deletion_protection` attribute, read by that name: a restore's protection
  lift no longer takes another boolean turned from true to false for one, and refuses it.

### Added

- `ssh <slug> [<box>] [-- <command>…]`: a shell on a deployment's box, or one command there, with
  the trust every run has (`SSH_KEY_FILE` and the box's host key pinned from its unit's state);
  the box named as `check` names it, left out when the deployment has one box made and powered on;
  the command's exit status is stowage-deploy's (128 + the signal's number for a session a signal
  ends).

## [0.2.2] - 2026-12-06

- A `take` handoff gives the box's `vm kit take` the public key beside `SSH_KEY_FILE`, which it
  takes: given the private key, it logged in with this user's default SSH keys instead, which a
  box need not admit, and the handoff failed (`Permission denied (publickey)`).
- `remove` lifts the protection of every unit it removes before it destroys any: a unit whose
  install handoff's issuer comes after it in the stack kept its box made only while the issuer was
  there, so removing the issuer first left the unit's protection lift planning its install
  destroyed, which the provider refuses, and every retry stopped there. A remove is recorded as
  under way before its first lift, and the record drops the units only once every one is
  destroyed: until a remove takes it up, every command that applies or backs the deployment up is
  refused, naming it.
- `remove <slug> <unit>` is refused while a unit that stays took a kit the unit removed issued:
  that unit's next apply would plan the kit's box destroyed.
- A take refuses an `SSH_KEY_FILE` that ends in `.pub`, naming the path without it.

## [0.2.1] - 2026-12-06

- Every item of `RELEASE_PUBLIC_KEY_FILES` written `~/…` is taken from the home directory: before,
  only the first was, and `release`, a fetch of a package the cache lost and the keys given to a
  unit's root at every apply looked for the others under the operator's directory. With no home
  directory known (`HOME` unset), a key written `~/…` is refused, naming `HOME`.

## [0.2.0] - 2026-12-06

- `rekey <slug>… | --all` rotates the state passphrase: with the new one as `STATE_PASSPHRASE` and
  the old one as `STATE_PASSPHRASE_OLD`, every state is written again with the new one (nothing
  planned or applied; a run stopped is taken up by the next), the state's backup written with the
  old one is deleted; `--all` then takes `STATE_PASSPHRASE_OLD` out of `.env` and seals the
  operator's files again. While `STATE_PASSPHRASE_OLD` is set, every other command that opens a
  unit is refused.

## [0.1.0] - 2026-12-06

- First release: stacks of Stowage releases on Scaleway and TrueNAS SCALE, each unit a product's
  OpenTofu root module from its signed release in the registry, pinned by digest: `create`, `add`,
  `remove`, `reconfigure`, `credentials`, `release`, `upgrade`, `stop`, `start`, `check`,
  `backup`, `backup import`, `restore`, `adopt`, `list`, `show`, `logs`, `tf`, `unlock`, `templates`, `bootstrap`, `version`.
  A deployment is made from a backup set (`create --from-set`), one taken before it was removed
  or one imported from another operator's archives and exports. A create option is taken by a
  unit whose root declares its variable or whose handoffs answer with it.
  States and records in the cloud's bucket or in a directory of the operator's machine. The
  operators' age keys (`AGE_RECIPIENTS`, 1 to 15) are post-quantum (`age1pq1…`) or classic,
  never both; the backup identity is made of their kind and keeps it, so keys of the other kind
  are refused for that store.
- Run live on TrueNAS SCALE: a release pinned, created, checked, backed up, upgraded and removed
  (states on the operator's machine), and deployments made fresh and made again from an imported
  set. Not yet run on Scaleway.
- A create option may be a map (`map: true`, `KEY=VALUE` entries, merged over a template's key by
  key). A secret option kept in an operator file is given to its root on every run; it may be
  generated at the unit's first create (`generate`: length and minimums of upper-case letters,
  lower-case letters and digits) and taken from a set's secrets exports by a create from a set and
  a restore (`from_export`); a lost file is refused, naming `bootstrap`, and a repeated unit taking
  such an option is refused (its instances would share the file).
- A release's inputs are given with `--input [<unit>:]KEY=VALUE` (and a template's `inputs`) on
  create, add and reconfigure, recorded per unit and given to its root's `inputs` variable.
- Backups stream through this machine, never whole in memory: through spool files of the cache
  whose name is removed as they are made, so nothing is left on disk however a run ends. A box's
  backup or restore stream is stopped after 10 minutes without a byte once it flows; a box has 4
  hours before its backup's first byte and 4 hours to end its restore once its archive is sent. A
  failed backup or import removes what it stored.
- One run at a time changes a deployment: each such command takes the deployment's lock in the
  store, and refuses while another holds it, naming it; `unlock` takes away a lock a run gone left.
- Without a terminal, a command that applies plans is refused before it does anything unless
  `--yes` is given. With `AGE_RECIPIENTS` set, a file `.env` names for the sealed operator's files
  that the seal cannot take (outside the operator's directory and `~/`) is warned of before
  `create`, `add`, `reconfigure`, `restore` and `remove` change anything, not only after them, and
  every such file is named at once.
- A command that runs OpenTofu with no executable `tofu` on `PATH` is refused before it takes
  anything (a backup's set time among it), naming the `PATH` searched and why; `backup --all`
  says it once.
- Each release's `SHA256SUMS` is signed keyless by the release workflow with cosign (ECDSA P-384,
  SHA-384): a Sigstore bundle beside it, checked with `cosign verify-blob` as README's Install
  shows.
