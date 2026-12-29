# Changelog

Releases of stowage-deploy. The top entry is the version the build carries; it is dated when it is
released (a pushed `v*` tag publishes it).

## [0.11.0]

### Changed

- **Breaking**: the store of the states, records, backups and sealed files is no cloud's: `.env` names it
  by the same keys whatever `PROVIDER`. A Scaleway `.env` adds `STATE_S3_ENDPOINT`
  (`https://s3.nl-ams.scw.cloud`, the bucket's region's), `STATE_S3_REGION` (`nl-ams`: the default,
  `us-east-1`, is not Scaleway's), `STATE_ACCESS_KEY` and `STATE_SECRET_KEY` (the values of
  `SCW_ACCESS_KEY` and `SCW_SECRET_KEY`, or a key with rights on the bucket alone); without them every
  command that reads the store is refused, naming them. The bucket and every object's key stay as they are: no state moves.
  TrueNAS and vSphere `.env` files already have these keys.
- `bootstrap` needs the store's keys and the age identity alone: no `PROVIDER`, no cloud's key.
- `init` writes the store's keys in a section of their own, once, for every cloud.
- An `.env` lacking keys is refused naming all of them at once: `STATE_PASSPHRASE`, the cloud's and the
  store's, with `STATE_S3_REGION` beside the store's while it is unset.
- `rekey` needs the store's keys and the passphrases alone: a rotation takes the deployments of every
  cloud in one run, with no `PROVIDER` and no cloud's key. `recipients` needs no cloud's key either.
- A `STATE_PREFIX` with an empty component, `.` or `..` (`../x`, `a//b`) is refused.

### Fixed

- Every `AWS_*` variable of the shell is kept from OpenTofu: `AWS_SSE_CUSTOMER_KEY` still reached its
  S3 backend, and a shell's AWS key reached OpenTofu with `STATE_STORE=local`. The operator's AWS files
  (`~/.aws/config`, `~/.aws/credentials`) are not read either: their default profile's settings (a FIPS
  endpoint, a CA bundle) broke every run. A registry reached by a Docker credential helper that
  reads them needs `REGISTRY_PULL_USER` and `REGISTRY_PULL_PASSWORD`.
- A cloud's variable of the shell never reaches OpenTofu, whatever the unit's cloud: every `SCW_*`, `SCALEWAY_*`,
  `TRUENAS_*` and `VSPHERE_*` one is dropped, and `~/.config/scw/config.yaml` is not read. `SCW_API_URL`
  sent the `.env`'s Scaleway key to the address it named.
- The tool's own secrets a shell holds for `bootstrap` (`STATE_*`, `REGISTRY_PULL_PASSWORD`) reach no
  program stowage-deploy runs: OpenTofu and its providers, `stowage`, `ssh`, `gpg`.
- The operator's OpenTofu CLI configuration (`~/.tofurc`) is never read, whatever the root's providers.
- A refused `STATE_S3_ENDPOINT` or `TRUENAS_ENDPOINT` written without its scheme
  (`<key>:<secret>@<host>`) was shown whole, its secret in it: it is now `(not a URL)`.
- An age identity put in `AGE_RECIPIENTS`, or in `AGE_IDENTITY_FILE` in place of its file's path, is
  refused without being shown. Any other value of
  `AGE_RECIPIENTS` that is no public key is named by its place.
- `rekey --all` on a store listing no deployment (a `STATE_PREFIX` or a bucket mistyped) took
  `STATE_PASSPHRASE_OLD` out of `.env` and said the rotation was done: it is refused, naming the store
  read, and the old passphrase is kept.
- A relative `STOWAGE_DEPLOY_HOME` with `STATE_STORE=local` had OpenTofu keep the states in the cache,
  apart from the records: it is the working directory's, whatever directory OpenTofu runs in. An
  operator who ran so moves each state back before any command: from
  `<cache>/work/<copy>/<root>/<that relative directory>/.state/…` to the same path under
  `<home>/.state/`; until then the unit is refused (next line).
- A unit recorded as applied whose state is not in the store was planned again from nothing, beside the
  machines it runs, and a `remove` dropped it unsaid: every command but `tf` is refused, naming the
  state, until it is put back or an empty file there says it is lost. A `remove` an earlier version
  stopped half-way is finished with that version before the upgrade: it deleted the states of the units
  it destroyed and left them recorded as applied (after the upgrade, an empty file at each lets it end).
- `bootstrap` takes a quoted `~/…` in `STATE_DIR` and `AGE_IDENTITY_FILE` as the home directory's, as do
  `STOWAGE_DEPLOY_HOME` and `STOWAGE_DEPLOY_CACHE`, and names the store it read when it holds no sealed
  files.
- `bootstrap` refuses a `STATE_PREFIX` no `.env` may hold, as every other command does.

### Added

- Each archive has a build provenance attestation on GitHub, which names the commit and the workflow
  run that built it: `gh attestation verify`, as SECURITY.md says.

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
