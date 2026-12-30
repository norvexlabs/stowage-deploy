# Operations

Every operation that changes anything works the same way: it plans, shows the plan's resources
(`+` made, `~` changed, `±` replaced, `-` destroyed), asks, and applies exactly the plan it showed
(`-y`, `--yes`, applies without asking; `-v`, `--verbose`, streams OpenTofu's whole output
besides the log). Without a terminal to ask on, a command that applies plans (`create`, `add`,
`reconfigure`, `credentials`, `upgrade`, `stop`, `start`, `adopt`, and `remove` and `restore`,
which ask for the slug) is refused before it does anything unless `--yes` is given, even one that
would find nothing to change (a scheduled `upgrade --all` or `start` gives `--yes`). The commands
that run OpenTofu (`tofu`, 1.13 or later) — `create`, `add`, `remove`, `reconfigure`, `credentials`,
`upgrade`, `stop`, `start`, `check`, `backup`, `restore`, `adopt`, `tf`, `rekey` — are refused before they
take anything when `PATH` holds no executable `tofu`, naming the `PATH` searched and why (a
scheduled job's `PATH` is bare: give it the directory, as a nightly `backup` needs); `backup
import` runs none. OpenTofu's output goes to `.cache/logs/<time>-<slug>-<unit>-<run>.log`.
One Ctrl-C stops a run gracefully; a second does nothing.

Nothing secret is written to the store. An interrupted operation is resumed by running it again:
it starts from the last unit applied or the last handoff taken.

The slug `operator` is reserved: the store keeps the operator's files under it.

## Commands

| Command | What it does |
|---|---|
| `init <product> --from <prefix>/<name>-installer --key FILE [--key FILE]… [--channel C] [--version V] [--cloud C[,C]…]` | a new operator's directory, the working directory (or `STOWAGE_DEPLOY_HOME`): refused when it holds `.env` (`.env exists: init makes a new operator's directory`), before anything is written. Each `--key` (required: a PEM public key, its first block a `PUBLIC KEY` or `RSA PUBLIC KEY` as Stowage reads it, or a release workflow's identity, a JSON object; a file name with a comma, a line break or a quote refused) checked, then copied into `keys/` (an identical file there kept, another refused); the product's first release pinned as `pin` pins it (`--version`, else the channel's latest: `stowage resolve … latest`; `--channel` default `stable`), its providers mirrored by the first run; what reaches the registry before `.env` exists is read from the environment alone, never an argument (`STOWAGE`, `REGISTRY_CA_FILE` — relative to the operator's directory —, `REGISTRY_PULL_USER`, `REGISTRY_PULL_PASSWORD`; unset: `stowage` on `PATH` and this machine's `docker login`; a value with a line break, or within quotes, refused before anything is written), and written into `.env` as given; then the stacks, then `.env` (0600): `PROVIDER` (`--cloud`'s first: `scaleway`, the default, `truenas` or `vsphere`), `RELEASE_PUBLIC_KEY_FILES` (`keys/…`), then every key of the tool, of the store ([Store](#store): one section, the same for every cloud), of each cloud `--cloud` names (separated by commas alone, each once; a section each, which for every one but the first begins with its own `SSH_SOURCES_<CLOUD>` and `PUBLIC_ADDRESS_<CLOUD>`) and of the product's descriptor (`env`), each under a comment of its meaning (a descriptor key's `description`, else its root variable; `(secret)`, `(a file's path)`; `required:` unless optional), a key with a default written commented out holding it, every other left empty — secrets included — but `PUBLIC_ADDRESS` and each `PUBLIC_ADDRESS_<CLOUD>`: `lookup` for `scaleway`, left to fill for a cloud on premise (`truenas`, `vsphere`), whose boxes see this machine at its address on their network. Each stack the descriptor offers (`stacks:`) is written to `stacks/<name>.yaml` before `.env`, one already there kept (warned); a unit it puts on a cloud `--cloud` does not name is warned of. A run that fails is run again as is |
| `doctor` | each check on the operator's directory, before anything is made, a failure with its fix, exit 1 when one fails: `stowage` (it names `release-discovery`: Stowage 0.62.0 or later), `opentofu` (`tofu version`), `.env` (it loads as every command loads it; the tool's keys, the store's, those of `PROVIDER`'s cloud, of each cloud a deployment uses and of each a stack in `stacks/` names, each with why it is checked: every one missing named; what a cloud only the stacks name lacks is a `!` line, never a failure: `create` refuses it. A stack that does not read is said on a `!` line), `release keys` (each `RELEASE_PUBLIC_KEY_FILES` key's fingerprint, `sha256:` of its DER public key as Stowage's `signed_by` names it; the file's first PEM block, a `PUBLIC KEY` or `RSA PUBLIC KEY`, as Stowage reads it: another first block refused; for a release workflow's identity, the workflow's name), `release <product>` per pin (its release still signed, read by `stowage resolve`, a yank since it was pinned said; each box's installer alike, at the revision pinned, by a key its roots are given: the public keys alone unless its descriptor says `workflow_identities: true`; its `.env` keys as every run checks them: required ones, `with` pairs, file keys), `deployed releases` (each release a deployment's units are at, checked as a pin's is: one refused is named with its units, a key taken out too early to be put back, each unit by its own cloud's root; left out when a key file failed its own check), `store` (a probe object, `<STATE_PREFIX>/operator/doctor-<hex>`, written twice with a conditional create, the second refused as the state lock and the backup identity need, then purged, every version; a probe that could not be removed fails the check, naming it; a second write that fails otherwise is said as it failed), `SSH_SOURCES` (this machine admitted, as an apply checks it, or said not checked, on each of those clouds, named: one more check, `SSH_SOURCES_<CLOUD>`, for each with a key of its own; a refusal for a cloud only the stacks name is a `!` line, once its keys are there; when the boxes of several of those clouds are all given `SSH_SOURCES`, a `!` line names the keys that give one its own), `age` (with `AGE_RECIPIENTS` set, a probe sealed for them opened by `AGE_IDENTITY_FILE`, and classic keys alone warned of on a `!` line after it, never failed; unset, said: nothing is sealed), `recipients` (with `AGE_RECIPIENTS` set, compared with the keys the store records its sealed objects sealed for, `<STATE_PREFIX>/operator/recipients`, read in clear, no identity needed: the same keys pass; others fail with the refusal every backup and seal would give, naming the keys it adds and lacks and the fix, `stowage-deploy recipients` or another operator's `AGE_RECIPIENTS` ([Changing AGE_RECIPIENTS](#changing-age_recipients)); no keys recorded passes, said: no backup identity yet, the first `create`, `reconfigure`, `backup` or `backup import` makes it and records them, or a backup identity whose keys are not recorded, a store made before stowage-deploy 0.9.0, with a `!` note that `recipients` would make a new backup identity on its first run; a store that cannot be read fails it). `create` runs it first, the pins' checks left out (it checks the products it opens), and with `--root-dir` (a development run) a failure of `stowage` or the release keys is warned of, not refused; it is refused when another check fails, but the cloud's keys and `SSH_SOURCES`, which it checks itself on the clouds it makes units on |
| `create <slug> [--stack S] [--location L] [-t\|--template T] [--with <unit>] [--from-set <time> [--unrecorded]] [--product P --root-dir D] [--input [<unit>:]KEY=VALUE]… [options]` | units in order, each made where the stack, `PROVIDER` and `--location` say ([Cloud and location](stack.md#cloud-and-location)); what every cloud needs is checked before anything is made; `repeated` units and optional units not named are left out. Handoffs run between applies (below). `later` values are left out. A unit takes the options its root on the cloud declares the variable of, and those a handoff of its product answers with: an option given that no unit takes is refused, and an `ask: true` option is asked only of a unit that takes it. `--input`: [Release inputs](#release-inputs). `--from-set` ([A deployment made from a set](#a-deployment-made-from-a-set)) |
| `add <slug> <unit> [<name>] [--location L] [--input [<unit>:]KEY=VALUE]… [options]` | an optional unit, or one instance of a repeated unit, placed as `create` places one ([Cloud and location](stack.md#cloud-and-location)); `--stack`, `--with` and `--from-set`, which are `create`'s, are refused |
| `remove <slug> [<unit> [<name>]]` | the deployment, a unit or an instance: every unit's destroy planned (unrefreshed) and checked first — refused, nothing more applied or recorded, when it would destroy a destroy-time step its root no longer declares (`tf … apply` first, or `tf … state rm` with the machines gone: [What stowage-deploy checks](contract.md#what-stowage-deploy-checks)) —, then recorded as under way, then every unit's protection lifted (an apply each, in reverse order, of protection changes alone: the whole plan when it does nothing else, else `-target` of what it lifts, nothing when that is none; the targeted plan's updates in place applied with it; refused before anything of that unit is applied (the units lifted before it stay lifted, the error naming them), naming its fix, when the plan destroys or replaces an object the state holds protected — tainted: `stowage-deploy tf <slug> <unit> [<name>] untaint '<address>'`; else `tf … state rm '<address>'` — a deposed object held protected included — or when the targeted plan creates, replaces, destroys or forgets anything — `tf … apply -target='<address>'` of what it needs first (allowed while the remove is under way), else `tf … state rm` of each target the state records as needing it; what `state rm` takes out is forgotten, not destroyed, a deposed object with its current one: what they made is deleted by hand: contract rule 6), then each destroyed in reverse order, then the record drops them; asks for the slug typed back. While a remove is under way (one stopped, its error naming the units whose protection is lifted already), every command that applies or backs the deployment up is refused (`a remove is under way …: remove <slug> [<unit> [<name>]] takes it up`), as is another unit's remove. A unit is not removed alone while a unit of the deployment needs it (wiring or `after`): `<slug>: <other> is wired to <unit> (or after it): remove <slug> <other> first` (for a repeated one, each of its instances: `remove <slug> <other> <name>, then …`); a repeated unit whose instances are all removed needs nothing. A unit is not removed alone while a unit that stays took a kit it issued (`<unit> took the kit <it> issued (<handoff>), which keeps its box <box> made`): remove that unit first when it is optional, or the whole deployment |
| `reconfigure <slug> [--input [<unit>:]KEY=VALUE]… [options]` | `later` values (a secret one into its option's operator file, sealed; the variable added to `given`), changed options (a map's or a list's given whole) and release inputs; SSH sources from `.env`; every unit applied, powered-off units left off |
| `credentials <slug>… \| --all` | the `.env` credentials given again: `secret_inputs_version` raised (a root replaces what depends on it), per unit whose root declares it; refused before the first when a unit was never made whole |
| `rekey <slug>… \| --all` | every state written again with `STATE_PASSPHRASE`, those written with `STATE_PASSPHRASE_OLD` read with it; with `--all`, once every one is, `STATE_PASSPHRASE_OLD` taken out of `.env`; the operator's files sealed again ([Rotating the state passphrase](#rotating-the-state-passphrase)); refused when `STATE_PASSPHRASE_OLD` is not set, and, with `--all`, when the store read lists no deployment (`no deployment in the store read, …`: the line is kept, as another store's or prefix's states may still need it) |
| `recipients` | the store's sealed objects sealed again for `AGE_RECIPIENTS` once it changed, under the operator's lock: a key removed makes a new backup identity, the one before kept for the sets encrypted to it; a key added alone keeps it; then the operator's files; each deployment whose boxes keep their own backups for other keys named, with its `reconfigure` ([Changing AGE_RECIPIENTS](#changing-age_recipients)). It needs the store's keys alone, no cloud's |
| `unlock <slug> \| operator` | the deployment's lock (`operator`: the operator's, which `recipients` and each seal of the operator's files hold) taken away once the run that held it is gone: its holder said, then asked (`--yes` without a terminal), the lock deleted when it is still the one shown ([One run at a time](#one-run-at-a-time)) |
| `releases <product>` | the product's pin, then the releases of its channel after the pinned version, from the registry alone (`stowage resolve --after`), each its version's latest revision signed by a release key, in the release scheme's order (Stowage's), a yanked one marked; the pinned version's latest revision when it is not the pin's (`pin` it again). It needs `.env`'s release keys, not the cloud's |
| `changelog <product> [<version>] [--to V]` | the changelog from the product's signed releases: each release after the pin on its channel up to the latest (`--to V`: up to V, refused when V is not after the pin: `V is not after the pin …`), or one version's section alone (a yanked one taken too); each section headed `## <version> (revision N)`, a yanked one marked, a release recording none said so. A version and `--to` together are refused |
| `pin <product> <version> [--from <prefix>/<name>-installer] [--channel C]` | the release's OpenTofu package fetched by `stowage fetch` (its signature checked with `RELEASE_PUBLIC_KEY_FILES`) into the cache; its descriptor read there (refused when it is another product's); the version is any word of letters, digits, `.`, `_`, `+` and `-` (up to 128, beginning with a letter or a digit): Stowage's release scheme validates it (`stowage fetch` refuses a version no scheme of the repository's releases takes); each box's installer resolved by `stowage resolve`, `<prefix>/<descriptor's name>` at that version on the package's channel (the `--from` installer at the revision fetched), refused when its release names another OpenTofu package than the one fetched; the providers of its roots on every cloud it may run on here mirrored (`PROVIDER`'s, those the directory's stacks give a unit of it, those its recorded units are on; a stack or record that does not read is warned of, and the first run on its cloud mirrors them); the pin written ([Releases and pins](#releases-and-pins)). Before it fetches, the changelog from the current pin to the version is printed, as `changelog --to` prints it, when the product is pinned from the same installer repository on the same channel; a version not after the pin there is warned of (`… is not after the pin … (before it, on another channel, or not published there): no changelog`), and a list Stowage refuses too; a first pin prints none. `--from` names the installer repository whose release ships the package, on a product's first pin; afterwards from the current pin. `--channel`: the channel to take it from (default: the one channel holding the version) |
| `upgrade <slug>… \| --all [--product P] [--no-backup]` | each unit whose release is not its product's pin (another version, revision, channel, signer, package or installer) moved to it: a backup set first, then each such unit, in order; a deployment at its pins is left as it is, with no backup (`--no-backup`: no backup set first). Never back: before anything is backed up or planned, each made box of a unit that moves runs `<short>-stow updates --version <V> --channel <C> --json` (read from the unit's state at its new pin: the release it leaves is never opened, so `--no-backup` needs the new release alone). A box at the pin's release passes (on a VM, the release its install runs when it is not its OS's); otherwise Stowage's answer decides, as stowage-deploy orders no release: the pin is refused, naming Stowage's reason, when Stowage offers it as no upgrade of the release the box runs (`<V> on <C> is no upgrade of <version> revision <r>, the release it runs`: not after it, yanked, or without what the box needs), its scheme orders versions with its own command (the box is upgraded by hand with `--unordered`), the box follows another channel (`pin --channel` that one), the release was published without its installer, the box went back from it by a rollback, or the channel's latest revision of the version is not the pin's (`pin` it again). A box whose installer does not answer within 2 minutes, or does not know `updates --json` (an installer too old: upgraded by hand), is refused; a powered-off unit that moves is refused (`start` it first); a unit never applied has no made box to ask |
| `stop`, `start <slug>` | power per unit, in reverse order for off and in order for on; a start is done when every box is ready. Refused before the first when a unit was never made whole (`<slug>/<unit> was never made whole: create it again, or remove it`). Planned without a refresh; the plan changes each box's server and its install's `power` alone (contract rule 5). A stop that fails between the server and the install is run again: the unit's record still holds the power it had |
| `check <slug>` | per box: `status --json`, the descriptor's check, `closed_ports`, `kit check` for every checkable handoff |
| `backup <slug>… \| --all [--new-identity]` | one set: every made box of every unit. The set's time (to the second) is taken first, by a conditional create of `backups/<time>/claimed`: a backup of the deployment started in a second another took is refused ("run it again"), and one that fails removes what it stored and gives its second back |
| `backup import <slug> [--stack S] --identity <file> --box <unit>[.<name>]/<box>=<archive>,<export>…` | a set of a deployment that does not exist yet, from backups taken elsewhere ([A deployment made from a set](#a-deployment-made-from-a-set)); the slug `import` is reserved |
| `restore <slug> [--set <time>] [--partial] [--unrecorded]` | everything checked before anything changes (sha256, objects opened with the backup identity, each box's with the one of the store's that opens its first object — the current one, or one a removal retired —, which that box is then given; exports marked `export: true`, each unit's restore plan planned and refused if it destroys anything outside its `remake`: contract rule 7, a wired unit planned with its upstream units' values as they are now, so a set older than an upgrade that changed those values may still be refused at a later unit's plan); then from the set: per unit in order, protection lifted, `-replace` of every `remake` address at the set's release with the exports, `restore --input -` per box, identities compared. [A backup nothing proves](#a-backup-nothing-proves) is asked about, before anything changes when the set shows it |
| `adopt <slug> [--drop '<unit>: <address>: <KEY>']…` | the units carried from another tool ([A deployment carried from another tool](#a-deployment-carried-from-another-tool)), in order: each planned at its product's pin, once the made boxes of every carried unit say the pin comes after what they run, asked before any unit is planned as `upgrade` asks them (a carried unit whose `settings.power` is `off`, or whose state has no `boxes` output, is warned of, not asked: stowage-deploy cannot start it; a box that does not answer is refused, naming its start by the tool that made it); refused (nothing recorded) when the record holds no carried unit, and, in one refusal, for a plan that destroys or replaces anything, or that, for an install it updates, takes away (or gives empty) an input the state gives a value (the provider would give it empty) or gives it another value; an input given empty or null counts as never given, and a new input passes. Each input is named `'<unit>: <address>: <KEY>'`, quoted as `--drop` takes it (the unit `<unit>[.<name>]`; never a value). The carried record's unit settings (its `deployment.json`, written by hand for an adopt) give the root variables that keep them, until the plan keeps every one. An input known only at the apply cannot be checked at plan: it is warned of, by name, before that unit's plan is shown and asked. `--drop`, an input taken away named as the refusal names it, lets that one go (one the root now gives in `secret_inputs_wo`, which the provider does not give empty); a malformed one is refused, one no plan of the run took away is warned of. An install the state holds by an import, whose inputs the state does not hold, is compared by the provider: its `plan_dry_run` (a root variable the unit's settings may give) says what taking it over changes. A unit applied records its product's pin and is no longer carried; a run that stops is run again, and takes up the units still carried |
| `version` | this stowage-deploy's version (the top CHANGELOG.md entry it was built from; `dev` from `go build`) |
| `list`, `show <slug>` | deployments, with where their units are (each location; `<cloud> <location>` when they are on several clouds) (`↑` a unit at another release than its product's pin: `upgrade`; `⇢` a unit carried from another tool: `adopt`); a deployment's units, boxes, names, power, releases, and each unit's cloud and location when they are not all in one place |
| `logs <slug>` | the last run's errors and its log |
| `tf <slug> <unit> [<name>] …` | OpenTofu itself on the unit's state, in a working copy of its own removed after the run (whatever it writes to the root, `init -upgrade` or `providers lock` say, never reaches the copy deployments share); `plan`, `apply`, `destroy`, `import`, `refresh` and `console` are given the variables an ordinary run gives the unit (its options, its upstream units' outputs, `deletion_protection = true`, and each kit its record names taken by its boxes, as the instance's empty path), so they plan what an ordinary run would; allowed while a remove is under way |
| `ssh <slug> [<unit>[.<name>]/<box>] [-- <command>…]` | a login shell on one of the deployment's boxes, or the command after `--` run there (its flags pass untouched; ssh joins its words with spaces and the box's shell reads them), with this process's standard input, output and error; a terminal is allocated on the box (`-t`) when standard input and output are both one here, none (`-T`) otherwise. The box is named as `check` names it, and only its unit's state is read; left out, the deployment's one box made and powered on. The trust is every command's on a box (below: SSH trusts the box's pinned key alone): `SSH_KEY_FILE` alone, the box's address, user and host key read from its unit's state, the host key written to a known_hosts file of the session's own (0600, removed when it ends). The remote command's exit status is stowage-deploy's; ssh's own failure (`255`) is "unreachable" (exit 1). An interrupt, hang-up, quit or termination stowage-deploy receives is passed to ssh, and a session it ends (or a signal that ends ssh) exits 128 + the signal's number (`130` for an interrupt), one received while ssh reads its options included. ssh's own `255` cannot be told from a remote command that itself exits `255`: both are reported as "the box did not answer, or the command itself exited 255". Refused: several boxes made and none named, or a box the deployment does not have (each naming the boxes, a reserved or powered-off one marked); no box made and powered on; a reserved box (`reserved, not made`); a unit powered off (`start <slug>` first) or never made whole; a made box its unit's root gives no address, user or host key (contract rule 4: the product's root is to fix; `tf <slug> <unit> [<name>] output boxes` shows what it gives); a flag before `--` but `-y` and `-v` (taken as `tf` takes them), and `--` with nothing after it. It reads the states and takes no lock ([One run at a time](#one-run-at-a-time)) |
| `templates` | the descriptors' templates, each read in its pin's package (fetched when the cache lost it); it needs `.env`'s release keys, not the cloud's |
| `bootstrap` | this machine an operator's again, from the sealed operator files: the store's keys and the age identity, no cloud's key ([Bootstrap](#bootstrap)) |

## Plain and styled output

The output for people is styled only on a terminal: colours, bold headings, rounded tables
(`list`, `show`, `templates`), OpenTofu's errors in boxes, and huh forms for the questions
(`--<option>` values, `remove`'s and `restore`'s slug, a plan's confirmation). Standard output and
standard error are judged each on its own, so `stowage-deploy list | cat` gives the plain table
while the hints on standard error keep their colours.

A stream is plain, byte for byte the text the reference shows, whenever any of these holds:

- it is not a terminal (a pipe, a file, a program reading it);
- `ACCESSIBLE` is set to a non-empty value, or `TERM=dumb` (accessible mode);
- `NO_COLOR` is set, to any value, even empty ([no-color.org](https://no-color.org)).

Plain, tables are aligned columns under their header, a failed run's errors are indented, and each
question is a plain line read from standard input, written on standard error (on the terminal
itself, `/dev/tty`, when standard error is not one), the description a form shows on the line
before; a secret is not echoed, even after the command is stopped (Ctrl-Z) and resumed. Ctrl-C,
Ctrl-D, a hang-up or a termination at such a question ends the command (`aborted`), never answers
it empty, and gives the terminal its echo back after a secret. The live progress line during a run
(a spinner, the time so far, OpenTofu's latest resource) needs standard input and standard error
to be terminals out of accessible mode: `NO_COLOR` takes its colours alone. Questions need
standard input to be a terminal (without one, a confirmation needs `--yes`, and a restore of
[a backup nothing proves](#a-backup-nothing-proves) `--unrecorded`).

## Handoffs during a create

For each handoff of the descriptor, once its `from` box is made:

1. Build the request from `describe --json`'s `handoffs` and the descriptor's `answers`.
2. Run `sudo <short>-stow kit create <handoff> --json` on the `from` box over SSH, with the request
   on standard input. Its `{kit, code}` is held in memory.
3. Give the kit to its target:
   - `mode: install`: the kit is written to a 0600 file in a 0700 temporary directory. Its path
     goes into `kit_var` and its code into `code_var` (`TF_VAR_*`, ephemeral). Then the `to` box's
     unit is applied. The file is removed after the apply.
   - `mode: take`: `<ctl_path> vm kit take <host> - --kit-code-file <fd>`, with the target's
     address, `--known-hosts-line`, user and SSH key.
4. `kit check` on the `from` box when `describe` says the handoff can be checked: exit `0`
   proven, `1` not proven (the create stops), `2` unknown (said, and the create goes on).

A handoff interrupted before its kit was taken is issued again on resume (contract rule 9).

Details:

- **Target unit.** A handoff's target is the applied unit whose `boxes` hold the `to` box, else
  the first unit in order whose product has it. Repeated instances take no install kit at create.
- **Two issuers of one kit.** When two units could give one box the same entry of the same `kit_var`
  (a repeated unit of the product beside the first), the first in the stack's order gives it.
- **Instance.** The kit's instance is the descriptor's `instance`, else the handoff's name. It
  goes in the request only when the descriptor gives one; it is refused when `describe` asks for
  one and the descriptor gives none.
- **After a kit is taken.** Every later apply still gives `kit_var` with that instance's key set
  to `""`, so the root keeps the box made. The record lists what was taken: `taken:
  ["<unit>[.<name>]:<handoff>"]`.
- **Take.** The target unit is refreshed first (`apply -refresh-only -auto-approve`), so
  `ctl_path` is this machine's. Then `<ctl_path> vm kit take <host> - --kit-code-file /dev/fd/3
  --known-hosts-line … --user … --ssh-key <SSH_KEY_FILE>.pub --no-input`, the kit on stdin and its
  code on fd 3, never in argv or the environment: the ctl's `--ssh-key` takes the public key file
  and logs in with the private key beside it, `SSH_KEY_FILE`. An `SSH_KEY_FILE` that
  ends in `.pub` is refused at load (`set SSH_KEY_FILE=<it without .pub>`); before the ctl runs, one
  whose path holds `%`, `$`, `"` or `\`, which ssh would read, is refused.
- **Kit files** go in the system temp directory (0700 directory, 0600 file), removed after the
  apply.
- **`kit check`** that cannot reach the box counts as unknown (`2`).
- **A bound.** The handoff loop is bounded, so a handoff taken but never recorded cannot spin.
- **Commands on a box.** The descriptor's `checks` and `identity` run as `sudo sh -c '<cmd>'`.
  ssh's own exit `255` is "unreachable", never the command's failure.
- **SSH trusts the box's pinned key alone.** Every command on a box runs through the system's `ssh`
  with `.env`'s `SSH_KEY_FILE` alone (`IdentitiesOnly=yes`) and the host key the unit's state
  records (`host_key_line`) in a known_hosts file of the run's own, under one alias: no global
  known_hosts, no `KnownHostsCommand`, no SSHFP record, no connection another ssh multiplexes
  (`ControlPath=none`), never trust on first use; these are the provider's options. A state's
  line that is not one `<host> <type> <base64 key>` is refused, as is a key file whose path holds
  `%`, `$`, `"` or `\`. Before the first command to a box, `ssh -G` reads the options without
  connecting: an OpenSSH before 8.5 runs without `KnownHostsCommand` (it knows none), and any
  other option it refuses (`~/.ssh/config`, `/etc/ssh/ssh_config`) stops the run, naming ssh's
  message, before anything is run on the box. `~/.ssh/config`'s other settings for the address
  (a port, a jump host) are kept.

Other rules:

- The protection lift of a restore runs with `-refresh=false` (a lost box answers nothing).
- A restore whose identity check fails (the box restored is not the set's: a run again would
  restore it the same) stops, recording that unit (`not_itself`): that set is never restored
  again (`restore` without `--set`, or with `--set` naming that set, is refused, as is `create`).
  `restore <slug> --set <another set>` takes its place, begun afresh (every unit of the new set
  made again from it, those done from the first included), when it holds every made box of that
  unit (`--partial` or not);
  `remove <slug>` is the other way. Meanwhile every command that applies or backs the deployment
  up refuses it, naming both. In a create from a set, it names `remove <slug>`: the set is not of
  these boxes.
- A restore under way is recorded (`restore: {set, partial, restored, done, not_itself}`; a
  create from a set's `{set, create: true, restored, done, not_itself}`). Running the same restore again (with `--partial` when it
  began so; recorded, so `--set` alone takes it up too) skips the units done, and a unit whose
  backups are restored (`restored`) runs its last apply alone. Another set is refused while one is
  under way. Meanwhile every command that applies or backs the deployment up (`create` without
  `--from-set` or with another set, `add`, `reconfigure`, `credentials`, `stop`, `start`,
  `upgrade`, `backup`, and `remove` of a unit or an instance) is refused, naming the command that
  takes it up; with `--all` the deployment is skipped, named in a warning, and `backup --all`
  fails for it (it goes without its backups). `remove <slug>` removes the whole deployment
  whatever it is. `restore <slug>` without `--set` takes up the set under way.
- A restore makes a unit's boxes again with the `stack_ipv6` they were made with (recorded); one
  whose stack says otherwise is refused before anything changes ([stack.md](stack.md#stack_ipv6)).
- A restore makes a stopped unit's boxes again running (`settings.power` becomes `on`): their
  backups reach them over SSH.
- Before any change, restore checks that each set unit exists with the same product and that each
  set box is still in its unit. A made box missing from the set is refused unless `--partial`. A
  unit whose root does not declare `secrets_export` and `restore_pending` is refused.
- The protection lift applies protection changes alone, as a remove's does
  ([Deletion protection](contract.md#6-deletion-protection)): what else changed since the last apply
  (`SSH_SOURCES`) is given by the apply that makes the boxes again.
- A handoff whose kit check said "not proven" is recorded as `unproven` and checked again first on
  the next run. A create is made only when every checkable handoff is proven. A handoff whose
  target unit is not in the deployment waits; `add` gives its kit at that unit's first install.
- `create` on an existing deployment refuses an option that differs from what an applied unit was
  made with, and points to `reconfigure`.
- Removing a deployment deletes its options' operator files, then seals the operator archive
  again.
- A box whose identity changed since the last set is refused by `backup` unless
  `--new-identity`. `--all` skips deployments with a unit off.
- `--stack` defaults to the only stack in `stacks/`.

## Option values

An option is given as `--<option> VALUE` (`--<option>=VALUE` alike); with `file_ok`, `@FILE` (read
from the current directory, else the operator's directory) or `-` (asked on a terminal). A list
option takes comma-separated values, repeated or not; a map option (`map: true`) takes
`KEY=VALUE` entries the same way (`--domains app=a.example,api=b.example`), each key and value not
empty and holding no `,` or `=`, a key given twice refused; the root gets an object. At a create, a
template's list is added to, and a template's map merged with, the values given (a key given
replaces the template's); a single value given replaces the template's. `reconfigure --<option>` gives a list or a map whole. A create run again
compares an option given for a unit made already with what that create would record, a template's
included: another value is refused, naming `reconfigure`. A secret option's
life (kept, generated, taken from a set's exports) is the descriptor's: [Secret
options](descriptor.md#secret-options).

## Release inputs

`--input [<unit>:]KEY=VALUE`, repeated, on `create`, `add` and `reconfigure`, gives a release's
inputs to a unit whose root declares the contract variable `inputs` (contract rule 3). It is cut at
the first `=`: the value is never read, and may hold `=` or `:`. The key is an input's (a letter or
`_`, then letters, digits or `_`; not `tls`); `KEY=` takes a recorded input away.

- A bare `--input` goes to the one unit of the run whose root takes `inputs`; with several, it is
  refused, naming them (`--input <unit>:KEY=…`). `--input <unit>[.<name>]:KEY=…` goes to that unit,
  refused when it is not of the run or its root takes no inputs; a key given twice for one unit (bare
  and named alike) is refused. At a create, a unit made already is left as it is: an input given
  it is refused unless it is the one recorded (the same create run again passes), and
  `reconfigure` changes it.
- The unit's inputs are recorded in its settings (`inputs`), merged key by key: the recorded ones,
  a template's (`inputs:`, at a create), then those given, each given key's value winning. Every
  run gives the root the record's (`{}` when none).
- stowage-deploy does not read the release's inputs: the root's installs take them, and Stowage's
  provider refuses, at plan and before anything runs, a key the release declares no input for or
  one `describe` marks secret. A secret input is a secret create option (`secret: true`) the root
  gives in its installs' `secret_inputs_wo`, never `--input`, whose value is recorded in clear.

## One run at a time

A command that changes a deployment — `create`, `add`, `remove`, `reconfigure`, `credentials`,
`upgrade`, `stop`, `start`, `backup`, `backup import`, `restore`, `adopt`, `tf`, `rekey` — takes its lock
first, a conditional create of `<prefix>/<slug>/lock` holding `{command, host, pid, since}`,
before it reads the record, and deletes it when it ends, failed or not (if the lock is still
its own). A second run on the deployment, from this machine or another operator's, is refused
while one holds it: `<slug> is in use: <command> on <host> (pid <pid>) since <time>; once that run
is gone (stopped, its machine lost), stowage-deploy unlock <slug>`. A run killed before it
releases its lock leaves it: `unlock <slug>` takes it away, once that run is gone (refused when the
lock changed after it was shown: run it again; done when it was released meanwhile). The store
has no compare-and-delete: `unlock`, and a run's own release, read the lock and then delete it, so
a lock released and taken by another run in the instant between the two would go too — unlock is
for a run gone, never one still running. A lock released between a run's
conditional create and its read of the holder is taken again, once. `--all` takes
each deployment's lock in turn; `upgrade`'s backup runs under its lock. `list`, `show`, `check`,
`logs`, `ssh` and `templates` read and take no lock: a session left open never holds the deployment
from another run.

The operator's lock, `<prefix>/operator/lock`, is taken the same way by `recipients` and by each seal
of the operator's files (after every command that changes a deployment, `rekey`, and first by
`backup`): one run at a time seals the operator's objects. A seal waits up to 30 seconds for it
(another run's seal is short), then is refused as a deployment's lock is (`operator is in use: …;
… stowage-deploy unlock operator`), warned of after a command, a failure of `backup`; `recipients`
is refused at once. `unlock operator` takes it away once that run is gone.

## A state not in the store

A unit the record says is applied has its state in the store. One whose state is not there (moved,
deleted, or this `.env` names another store) is refused by every command that opens it, `remove` and
`rekey` too, `tf` alone excepted: `<slug>/<unit>: applied, but its state is not in the store read, …`,
naming the store and the state's key. Planned from nothing, everything it made would be made again
beside what runs.

- **Put it back** at that key as it was, still encrypted: an earlier version of the object, or a copy
  (`tf <slug> <unit> state push <file>` takes a state in clear alone).
- **Lost for good**: put an empty file (0 bytes) at that key. It says that nothing is known of what the
  unit made. `rekey` passes over it, and a remove of the unit (`remove <slug> <unit> [<name>]` when it
  can be removed alone, else `remove <slug>`, which destroys the deployment's other units too) warns
  that nothing of it is destroyed and drops it: delete its machines on the cloud by hand. Any other run
  would make the unit again. What another unit is wired from it is left out of that unit's own remove;
  where its root requires the value (a variable with no default), OpenTofu refuses (`No value for
  required variable`): give it by hand, `tf <slug> <that unit> apply -var <variable>=<value>` (with `-var
  deletion_protection=false` where its root declares it), then the same with `destroy`, then the remove
  again.

## Rotating the state passphrase

`STATE_PASSPHRASE` encrypts every state and plan. To change it (one that leaked, an operator gone):

1. In `.env`, the passphrase the states were written with goes to `STATE_PASSPHRASE_OLD`, the new
   one (16 characters at least, another) to `STATE_PASSPHRASE`. Every operator sharing the store
   takes the new `.env` before step 2: a deployment another operator makes with the old passphrase
   once the run has ended is not rekeyed.
2. `stowage-deploy rekey --all`: per deployment under its lock, every unit and instance its record
   holds (carried ones and ones a restore holds included), its state read and written again in two
   passes: once with the new passphrase under the key provider name `state_next` (the old one,
   under `state`, reading it), then under `state` (the new one, under `state_next`, reading it).
   OpenTofu finds a key provider's metadata in a state by its name, so a state opens only under
   the name it was written with: the second pass gives the contract's name back. Each pass is
   `tofu state pull` piped in memory into `tofu state push -`, in the unit's working copy of its
   package (a carried unit's at its product's pin), initialised as every command initialises it
   (its providers from the mirror), once per encryption: nothing is planned or applied, no
   variable is needed, and the state in clear never reaches a file. Each state is then opened with
   `STATE_PASSPHRASE` alone, or the run fails. Before a state's first write, its `.backup` beside
   it is deleted: OpenTofu's local backend keeps there the state before its last apply, written
   with the old passphrase, which a pull and push never replaces. Each unit says `no state`,
   `already written with STATE_PASSPHRASE` or `written again`.
3. `rekey --all` lists the deployments again once those listed are done, until none is new (one
   recorded meanwhile is rekeyed too). A store that lists none at all is refused, the store read
   named and the `STATE_PASSPHRASE_OLD` line kept: another bucket or `STATE_PREFIX` looks the same. If
   the store is the right one, it holds no state: take the line out by hand, then `stowage-deploy
   recipients` seals the operator's files without it. A unit recorded as applied whose state is not in
   the store is refused too, the line kept. Then `rekey --all` takes the
   `STATE_PASSPHRASE_OLD` line out of `.env` (every other line kept as written, the file replaced
   at once, written as this user with its mode kept, a link followed), then seals the operator's
   files again ([Bootstrap](#bootstrap)): the sealed `.env` holds the new passphrase and not the
   old. When `.env` cannot be written, nothing is sealed and the refusal says to take the line out
   by hand, then seal (`backup --all` seals the operator's files first). A deployment removed
   since it was listed is skipped, named; one another run holds the lock of stops the run, which is
   run again.
4. The other operators, once `rekey --all` has ended, take the `STATE_PASSPHRASE_OLD` line out of
   their own `.env` (or take the sealed `.env` again with `bootstrap`): their commands are refused
   until then, the refusal saying so. `rekey <slug>…` leaves `.env` as it is
   and seals it as it is. Until `STATE_PASSPHRASE_OLD` is out of `.env`, every command that opens a
   unit is refused, naming `rekey --all`: a state may open with either passphrase until every one
   is written again.

A run stopped anywhere (a pass, a deployment) is taken up by running it again with the same two
passphrases: a state written by the first pass alone is read by the next run's first pass under
`state_next`, with the `STATE_PASSPHRASE` that run had. A state that opens with neither passphrase
stops the run, named, and is left as it was; the refusal says that a state a stopped run wrote
once opens only with that run's `STATE_PASSPHRASE`. `rekey <slug>…` rekeys those
deployments alone. `rekey` needs the store's keys and the passphrases alone: `PROVIDER` and the
clouds' keys are not read, and one run takes the deployments of every cloud. A bucket that keeps object versions keeps each state's earlier versions,
written with the old passphrase: delete them where a leaked passphrase is the reason.

## Changing AGE_RECIPIENTS

The backup identity and the operator's files are sealed for `AGE_RECIPIENTS`, and the keys they are
sealed for are recorded beside them (`<prefix>/operator/recipients`). To add or remove an operator:

1. Change `AGE_RECIPIENTS` in `.env`.
2. `stowage-deploy recipients`, with `AGE_IDENTITY_FILE` holding an identity the store's objects
   are sealed for and one of the new `AGE_RECIPIENTS` (an operator kept; to replace your own key,
   the old identity and the new, both in the file). It is refused, nothing written, when the file
   holds no identity of `AGE_RECIPIENTS` (`AGE_IDENTITY_FILE holds no identity of AGE_RECIPIENTS'
   keys: …`): sealed for keys no one holds, every backup would be lost. Under the operator's lock,
   it compares `AGE_RECIPIENTS` with the keys recorded:
   - a key added alone: the backup identity is kept, sealed again for `AGE_RECIPIENTS`, with the
     retired ones; the operator added opens every set the store holds;
   - a key removed (or no keys recorded: a store made before stowage-deploy 0.9.0, where an
     addition cannot be told from a removal): a new backup identity, of the store's kind, for the
     backups from here on; the one before is retired, kept with the others in
     `<prefix>/operator/backup-identity.retired.age`, all sealed for `AGE_RECIPIENTS`, so every set
     encrypted to one of them is restored with it (`restore` gives each box the one that opens its
     backup);
   - nothing changed: everything sealed again.

   Then the keys are recorded and the operator's files sealed for them. It writes the retired
   identities first, the backup identity next, its public key, the record last: a run stopped
   anywhere leaves every identity sealed in the store, for the keys before or the new ones, and
   the keys before recorded, so the same operator runs it again as is. No backup identity yet: nothing is sealed but the operator's files (the first
   `create`, `reconfigure`, `backup` or `backup import` makes it, and records the keys).
3. Each deployment whose boxes keep their own backups (`keep_local`, the root's `backup` variable)
   encrypted to other keys is named: `stowage-deploy reconfigure <slug>` gives them the new ones.
   A backup pulled by `backup` is encrypted to the keys of the run, so needs none.
4. The other operators take the new `AGE_RECIPIENTS` (by hand, or the sealed `.env` again with
   `bootstrap`). Until then, with the keys recorded, a backup, `create`, `reconfigure`, `backup
   import` or a seal of the operator's files for any other keys is refused before it encrypts
   anything: `AGE_RECIPIENTS differs from the keys the store's sealed objects are sealed for
   (<prefix>/operator/recipients); it adds …; it lacks …: if you changed it, stowage-deploy
   recipients seals them for it; if another operator did, take their AGE_RECIPIENTS into .env`.
   A backup that started before the record changed is encrypted to the keys it started with.
   `stowage-deploy doctor` reports the same difference, its `recipients` check failing with that
   message, before a command refuses it (and `create`, which runs it first, stops there).

What a removed operator keeps: every set made before the removal (each backup and export is
encrypted to `AGE_RECIPIENTS` too, and they could open the identity it was encrypted to), any key
or file they copied (the backup identities, `.env` with the cloud's and the store's keys and
`STATE_PASSPHRASE`),
and, in a bucket that keeps object versions, the earlier versions of the sealed objects. Removing
them stops the sets made from here on and the sealed objects' current versions alone: where they
are no longer trusted, also rotate what `.env` holds (the cloud's and the store's keys,
`STATE_PASSPHRASE`: [Rotating the state passphrase](#rotating-the-state-passphrase)).

## The provider mirror

Each provider a root's `required_providers` names that is in no registry (`norvexlabs/stowage`)
must be pinned to one exact version. It is installed into `.cache/mirror`, checked as its
README says: the key from `keys/norvexlabs-gpg-public.asc` at the release tag, read by `gpg` (in
a keyring of its own, removed after) and its fingerprint compared with the one pinned in the tool,
`gpgv` against that key alone, then the zip against `SHA256SUMS`. Every unit
runs with `TF_CLI_CONFIG_FILE=.cache/tofu/cli.tfrc`, which serves the mirror: the operator's own CLI
configuration (`~/.tofurc`) is never read.

## Bootstrap

The sealed operator archive carries its own manifest: `.env`, `stacks/`, `pins/`, every file
`.env` names, every option's operator file. Bootstrap needs only the store's credentials and the
age identity. The archive is encrypted to the operators' public recipients, not signed: anyone
who can write the store and knows a recipient could seal one, so what bootstrap writes is limited.
Outside `~/` it writes only `.env`, `stacks/*.yaml`, `pins/*.env`, the files `.env` names, and
options' operator files; never `.cache/` or any other dot-directory, whatever the manifest lists.
It writes nothing from an archive that is incomplete or lists anything else. A file already there
with the sealed content is kept; one already there with other content refuses the whole run,
nothing written, naming each (`already here and different …: move them away to take the sealed
ones`). It restores a `~/` file only when the sealed `.env` names it, names the key whose `.pub`
it is, or it is the tool's default SSH key (`SSH_KEY_FILE` unset).

There is no `.env` yet, so bootstrap reads its keys from the environment alone, never from a
file: the store's (`STATE_S3_ENDPOINT`, `STATE_BUCKET`, `STATE_ACCESS_KEY`, `STATE_SECRET_KEY`, and
`STATE_S3_REGION`, the endpoint's region, when it is not `us-east-1`: [Store](#store)), or
`STATE_STORE=local` and `STATE_DIR` for a local one; `STATE_PREFIX` when it is not `stowage-deploy`;
and `AGE_IDENTITY_FILE` when the identity is not `~/.config/sops/age/keys.txt`. A path given as `~/…`,
quoted in the shell, is the home directory's, as in `.env`. It reads no `PROVIDER`
and no cloud's key: they come back in the sealed `.env`. A store's key missing is refused, every one
named (`the environment lacks …`) and `STATE_S3_REGION` beside them when it is unset, nothing
written; a store that holds no sealed files is named (`not in the store read, …`). It writes into the operator's directory
(`STOWAGE_DEPLOY_HOME`, else found as every command finds it: run it in a new, empty directory).
With the store in Scaleway's Object Storage:

```sh
mkdir ~/ops && cd ~/ops
STATE_S3_ENDPOINT=https://s3.nl-ams.scw.cloud STATE_S3_REGION=nl-ams \
  STATE_BUCKET=… STATE_ACCESS_KEY=… STATE_SECRET_KEY=… stowage-deploy bootstrap
stowage-deploy list
```

The sealed `.env` it writes holds every other key, `STATE_PASSPHRASE` among them, and the options'
operator files come back with it (a generated administrator's password, say). So what an operator
keeps off this machine is the age identity and the store's credentials; the operator's directory
itself holds its secrets in clear ([The operator's directory](#the-operators-directory)) and is
never the only copy once `AGE_RECIPIENTS` is set.

## Store

One store holds every deployment's states, records, backups and sealed files, whatever cloud its
boxes are on: an S3-compatible bucket `.env` names by keys of its own, never by `PROVIDER`. It may be
a cloud's object storage, that cloud's or another's, or a service of the operator's. Changing
`PROVIDER` moves nothing.

| Key | |
|---|---|
| `STATE_S3_ENDPOINT` | required: the store's URL, `https://<host>[:<port>]`, its certificate trusted by this machine (a cloud's own setting, `TRUENAS_INSECURE` or `VSPHERE_ALLOW_UNVERIFIED_SSL`, does not cover the store); `http://` on a trusted network alone; no path, user, query or fragment |
| `STATE_S3_REGION` | the region the endpoint is of, which every request is signed for (default `us-east-1`, wrong for a cloud's store elsewhere) |
| `STATE_BUCKET`, `STATE_ACCESS_KEY`, `STATE_SECRET_KEY` | required: the bucket, and the store's key: one of its own, with rights on that bucket alone, or a cloud's |
| `STATE_LOCK` | `true` (default) or `false`, exactly: OpenTofu's lock file in the bucket (conditional writes) |

Each required one missing is refused, every one named at once (`.env lacks STATE_ACCESS_KEY …`), with
`STATE_PASSPHRASE` and the cloud's missing keys beside them, and `STATE_S3_REGION` when it is unset.
In Scaleway's Object Storage the endpoint is its region's and
the region must be the same: `STATE_S3_ENDPOINT=https://s3.nl-ams.scw.cloud`,
`STATE_S3_REGION=nl-ams`; the key is an API key's, `SCW_ACCESS_KEY` and `SCW_SECRET_KEY`'s values or
another's (its default project the bucket's).

OpenTofu gets the store's key in its environment alone (`AWS_ACCESS_KEY_ID`,
`AWS_SECRET_ACCESS_KEY`), redacted from the logs, never in its backend configuration or an argument;
no cloud's key is given under those names, and the store's under no other. Every `AWS_*` variable of
the operator's shell (a session token, a profile, another endpoint, a customer encryption key) is
taken out of OpenTofu's environment, and the operator's AWS files (`~/.aws/config`,
`~/.aws/credentials`) are read as empty (`AWS_CONFIG_FILE` and `AWS_SHARED_CREDENTIALS_FILE` name
`/dev/null`), with `STATE_STORE=local` too: the backend takes the `.env`'s settings and key alone. A
product's root with an AWS provider takes its credentials by variables ([contract](contract.md#1-backend)). The backend addresses the bucket by path. The store must honour conditional
writes (`If-None-Match`): stowage-deploy writes the locks and the backup identity with them (two
operators never make two), and OpenTofu's lock file needs them.

Everything is under `STATE_PREFIX` (default `stowage-deploy`; no space, no leading, trailing or double
slash, no `.` or `..` between slashes) in the bucket, or, with `STATE_STORE=local`, in a directory of this
machine (below):

```
<prefix>/<slug>/deployment.json                         {format, slug, stack, units: {<unit>: {product, cloud, location, pin, settings, given, kept, applied, dev, carried} | {product, instances: {<name>: {cloud, location, pin, …}}}}, taken, unproven, restore, removing}; never a secret
<prefix>/<slug>/<unit>[.<name>].tfstate                  OpenTofu's state (encrypted by OpenTofu)
<prefix>/<slug>/lock                                     {command, host, pid, since}: the run changing the deployment holds it
<prefix>/<slug>/backups/<time>/<unit>[.<name>].<box>.age each box's backup
<prefix>/<slug>/backups/<time>/<unit>[.<name>].<box>.export.age  each box's secrets export, taken with its backup
<prefix>/<slug>/backups/<time>/claimed                   the set's time, taken by its backup (or its import) before anything else (a conditional create)
<prefix>/<slug>/backups/<time>/set.json                  {format, time, units: {<ref>: {product, pin, boxes: {<box>: {object, sha256, release, identity}}}}}, written last
<prefix>/operator/files.tar.age                          the operator's files, sealed for AGE_RECIPIENTS
<prefix>/operator/backup-identity.age, .pub              the backup identity
<prefix>/operator/backup-identity.retired.age            the backup identities a removal retired, one private key a line, sealed for AGE_RECIPIENTS
<prefix>/operator/recipients                             the keys the sealed objects are sealed for, one a line (sorted)
<prefix>/operator/lock                                   {command, host, pid, since}: the run sealing the operator's objects holds it
```

**The backup identity** is made by the store's first create, reconfigure, backup or import: an
age identity of `AGE_RECIPIENTS`' kind, post-quantum (ML-KEM-768 + X25519, `age1pq1…`) when they
are post-quantum, classic (X25519, `age1…`) otherwise. Its private key is sealed for
`AGE_RECIPIENTS`, its public key in clear beside. Every box's backup is encrypted to it and to
`AGE_RECIPIENTS`, which are therefore of its kind: `AGE_RECIPIENTS` of the other kind is refused by
create, reconfigure, backup, import and `recipients` (`the backup identity (…) is classic (age1…) and
AGE_RECIPIENTS post-quantum …`). The keys it is sealed for are recorded with it; `recipients` seals
it again for others, and replaces it when one is removed, keeping the one before
([Changing AGE_RECIPIENTS](#changing-age_recipients)). To move a store's deployments to keys of the other kind, give
them to a new store (another `STATE_PREFIX`), and make each deployment there from a set of this
one: `backup import` of its archives and exports, then `create --from-set`.

A `pin` in `deployment.json` and in `set.json` is the release a unit runs: `{from, version,
revision, channel, opentofu, signed_by, installers}` (the pin file's keys, [Releases and
pins](#releases-and-pins)), so a unit and a backup set name their OpenTofu package by digest.
`dev` is `{root_dir}` (an absolute path; another is refused) for a unit made from a local package directory.

Each of the two has its own `format`:

- `deployment.json` is written in format 4: `cloud` and `location` are each unit's (each instance's,
  for a repeated unit), always there, a carried unit's too; one missing, or either at the record's
  top, is refused. A record of format 2 or 3 holds one `cloud` and one `location` at its top
  (missing, or given by a unit, refused), read as every instance's; the next command that writes the
  record writes it in format 4. A stowage-deploy before 0.11.0 refuses a record of format 4 with
  "upgrade stowage-deploy", in every command that reads it: `list` and each `--all` among them, for
  the whole store. Every operator upgrades before one of them changes a deployment.
- `set.json` is written in format 2, or 3 while a pin in it was signed by a release workflow, which a
  stowage-deploy before 0.10.0 refuses naming its upgrade. It holds no cloud or location: `restore`
  makes the boxes again where the deployment's record says, `create --from-set` where a create
  makes them ([Cloud and location](stack.md#cloud-and-location)).

Of either, format 1 (written when releases came from a git repository) is refused, naming what it is,
and a newer format is refused with "upgrade stowage-deploy". A set of format 1 is restored by the
stowage-deploy that wrote it; upgrade, then back up.

**Local state** (`STATE_STORE=local`: tests, trials, or a deployment this machine alone runs): every key above is a file under
`STATE_DIR` (default `.state` in the operator's directory; a relative one is the operator
directory's), 0600 in 0700 directories, backups included (on this machine alone: a copy of them
elsewhere is the operator's to make), written whole (a temporary file renamed); a removed key's
directory stays, empty when it held nothing else (a failed backup's set directory: no key, never
read as a set); a state is
OpenTofu's local backend's, still encrypted. The bucket's keys (`STATE_S3_ENDPOINT`,
`STATE_S3_REGION`, `STATE_BUCKET`, `STATE_ACCESS_KEY`, `STATE_SECRET_KEY`, `STATE_LOCK`) are then
neither needed nor read. Each unit runs on OpenTofu's local backend: the
root still declares its empty `s3` backend block (contract rule 1), and stowage-deploy writes
`backend_override.tf` (`terraform { backend "local" {} }`) into the unit's working copy, the
state's file given by `-backend-config`. Nothing kept there survives this machine: no other
operator sees the deployments, and `bootstrap` has nothing to read elsewhere.

### Archives through this machine

A box's backup is never held whole in memory: `backup` streams it from the box (`backup run
--output -` over SSH) into a spool file, hashing it as it comes, then checks it (its sha256 against
the box's `--json` line, each object an age file) and streams it to the store; `restore` and
`create --from-set` stream each backup of the set from the store into a spool file, check it there
(its sha256 against `set.json`, each object opened with the backup identity) before anything
changes, and stream it to its box (`restore --input -`); `backup import` reads each archive from
its file and writes it again, object by object, to a spool file. A spool file is made in
`.cache/spool/` (0700) with mode 0600, and its name is removed as it is made: nothing of an archive
is left on disk however the run ends, killed included. The spool's disk needs room for one box's
backup during `backup`, the whole set during `restore` and `create --from-set` (each box's backup is
checked before anything changes), and every imported archive plus its largest object during `backup
import`.

A box's backup or restore stream is stopped when no byte of it moves for 10 minutes once it flows,
whatever its length; the box has 4 hours before its backup's first byte (Stowage writes the whole
backup on the box before it sends it) and 4 hours to end a restore once its whole archive is sent.
A `backup` or `backup import` that fails removes the objects it stored, its `set.json` included
(every version of each, on a versioned bucket), within 2 minutes, and gives its set's time back.
An object whose removal failed is named in its error, as one that may still be in the store, and
the set's `claimed` is then kept, so no run takes that time until the operator has removed them
by hand.

### A backup nothing proves

A backup taken by a release built with Stowage 0.74.0 or later carries a seal (an object of its archive,
`….seal.age`), and the secrets export stored beside it holds the key that proves it
(`STOWAGE_BACKUP_KEY`): the box made again from that export finds its backup proven. `restore` and
`create --from-set` always give a box its backup with that proof required first, and restore one
nothing proves only once the operator said so.

**Before anything changes**, what the set shows is asked, once, naming every box concerned: a backup
with no seal (taken by a release built before Stowage 0.74.0), or an export without the key (taken
before the release that brought it). Refused, nothing was lifted, replaced, made or recorded, nor an
operator file written. The units a run taken up has restored already are left out.

**Once a box is made and refuses its backup**, nothing restored, it is asked about for that box: its
seal was made with another key (another install's backup, or a seal changed: the box cannot tell
which). On a "no", or without a terminal, the run stops there: the box is made and empty, and waits
for a backup (the unit's other boxes may be restored already). Then:

- only for a backup you made: take the run up with `--unrecorded` (the command the refusal names);
- else make the whole deployment again from another set. **This destroys every box of the deployment and
  its data**, the units already restored and those the restore left alone (`--partial`) included: only
  what the other set holds comes back. Before the remove:
  - save by hand, on the box, what a box missing from that set holds: `backup` is refused while the
    restore is under way;
  - note each unit's `cloud` and `location` (`show <slug>`) and write them in the stack where it gives
    none, and note the options the deployment was made with: a set holds no place, and the remove deletes
    the record and the options' files ([to make a unit again](stack.md#to-make-a-unit-again), steps 2 and 3).

  Then `remove <slug>`, which keeps the sets, and `create <slug> --stack <stack> --from-set <another set>`
  with those options. The reserved addresses go with the remove.

Another set given to `restore` or `create` is refused while this one is under way.

Restored unchecked (`restore --unrecorded` on the box), a database dump's statements run with its
migrate role's rights, and a volume's files are replaced as the archive has them. Say yes only for a
backup you made. `--unrecorded`, given to `restore` or to `create` with `--from-set` (a `create`
without it refuses the flag), says yes for every box left to restore, one that refuses its backup later
included. `--yes` does not: without a terminal the run is refused, as at a "no", naming the command to
run with `--unrecorded`.

A yes to a question is of the boxes it names, for that run alone, and is not recorded. A run that stops
later for another reason names the command that takes it up without `--unrecorded`, and that run asks
again, for the units not restored yet. The command holds `--unrecorded` when the run was given it.

Any other failure of a box's restore is reported as the box says it, never asked about nor tried
unchecked, `--unrecorded` given or not: a backup that differs from its seal, an object the seal does
not name, a seal that is damaged or does not read.

The box's restore has no exit status or JSON of its own for a missing proof: stowage-deploy reads
Stowage's message, whole, on the last line of its standard error. A release that words it otherwise
has its refusal reported, not asked about.

### A deployment made from a set

A deployment lost, or made by another tool and taken up from its backups rather than its states,
is made again from a set of its slug: one a backup took before a `remove`, or one `backup import`
makes from what the old boxes left.

`backup import <slug> [--stack S] --identity <file> --box <unit>[.<name>]/<box>=<archive>,<export>…`
is refused for a slug that has a deployment. A `--box` is split at its last comma: the archive's
path may hold one, the export's may not. Each `--box` names a box of a unit of the stack and
two files: the box's archive, as `<short>-stow backup run --output -` writes it (a tar of age
objects, the dump or a volumes backup's manifest last), and its secrets export, as `<short>-stow
secrets export -o - --recipient …` writes it (an age file holding `export: true`). `--identity` is
an age identity file opening both (the keys the old boxes encrypted to). A relative path is read
from the current directory, else from the operator's directory when it is there, as an option's
`@FILE` is. Before anything is written:
each object is opened with it and encrypted again to the backup identity and `AGE_RECIPIENTS`, in
order under its name (anything but a whole tar of age objects is refused); the archive's release is
read from its last object's name (`<name>-<profile>-<UTC time>-<version>-r<revision>.pgdump.age` or
`.manifest.age`, as Stowage names a backup) and must be the product's pin (otherwise refused,
naming `stowage-deploy pin <product> <version>`); each export must open and be an export, and
is sealed for `AGE_RECIPIENTS`. The set's time is then claimed as a backup claims it, the archives
and exports stored, `set.json` last (the product's pin, each box's object, sha256 and release; no
identity). It prints the `create` that takes it.

`create <slug> --from-set <time>` makes a deployment that does not exist from its set (refused for
one that exists: `restore` restores that one; refused with `--root-dir`). The stack's units are
made, and the set's (an optional unit or a repeated unit's instance among them), each unit of the
set at the set's release, its root required to take `secrets_export` and `restore_pending`. The set
is checked first as `restore` checks it (sha256, objects opened with the backup identity, exports
marked, [a backup nothing proves](#a-backup-nothing-proves) asked about). Every handoff whose target box is in the set is recorded taken and never run: the box's
export holds what its kit gave (contract rule 8). Each unit of the set is applied with its boxes'
exports and `restore_pending = true`, its plan refused before it is applied when the boxes it makes
are not the set's (a box of the set left reserved, a box made that the set has no backup of); then
each box is given its backup (`restore --input -`), its identity compared with the set's when the
set holds one, and the unit applied with `restore_pending = false`, without the exports. The create
from a set is recorded (`restore: {set, create: true, restored, done}`): run again, `create <slug> --from-set
<time>` takes it up (a unit whose backups are restored runs its last apply alone), and `create` or
`restore` without it is refused, naming it.

A box made from its export takes no first-install value: an optional `.env` key that gives one (a
VPN's join key, say) is to be left unset in `.env` for a create from a set. stowage-deploy gives
`.env`'s keys as usual, and a root that takes such a value refuses it beside an export (contract
rule 8), naming it, at that unit's plan: the units before it in the stack's order are made by
then, and the same create, the key unset, takes it up.

### A deployment carried from another tool

A deployment another tool made is taken up by copying each unit's state to its key above (it must
open with `STATE_PASSPHRASE`) and writing its `deployment.json` by hand, each such unit marked
`"carried": true` with no `pin` (and no `applied` or `dev`: a carried unit with one is refused), and with its `cloud` and
`location` (`"format": 4`, [Store](#store));
its `settings` give the root variables that keep what the installs run with. Every command but
`adopt` and `list` refuses a deployment holding a carried unit, naming the units and `stowage-deploy
adopt <slug>`; with `--all` (`backup`, `upgrade`, `credentials`) such a deployment is skipped,
named in a warning (a record that does not read is kept: its own run fails, named; when every
deployment is carried, `--all` is refused); the operator's files leave carried units out. `adopt` opens every carried unit at its
product's pin from the start (a unit's wiring and the handoffs it takes read the units still
carried), plans each in order, and records a unit's pin once it is applied (the commands table).

## Clouds

`.env`'s `PROVIDER` names the default cloud (`scaleway` when unset; an unknown one is refused naming
those there are): that of a new unit whose stack names no `cloud`
([stack.md](stack.md#cloud-and-location)). A deployment may have units on several clouds
([an example](guide.md#one-deployment-on-two-clouds)), and each runs on the one its deployment's record
holds, whatever `PROVIDER` is. There is one account per cloud, its keys in the one `.env`.

A command asks for the keys of the clouds of the units it applies or destroys, and of those alone.
Every other unit is read from its state in the store.

| Command | The clouds whose keys it asks for |
|---|---|
| `create`, `add` | those of the units it makes, and of the units made already it applies again (given a kit, or wired from the new one) |
| `reconfigure` | every unit's |
| `credentials` | those of the units whose root declares `secret_inputs_version` |
| `upgrade` | those of the units that move |
| `stop`, `start` | those of the units whose power changes |
| `restore` | those of the set's units, the ones a run taken up has done left out |
| `adopt` | those of the carried units |
| `remove` | those of the units removed |
| `tf` | its unit's |
| `doctor` | `PROVIDER`'s, and those of every deployment's units |
| every other (`list`, `show`, `check`, `ssh`, `backup`, `pin`, `rekey`, …) | none |

The keys are checked before the command changes anything in the deployment (with `--all`, in each
deployment as its turn comes), every one missing named with the units it is for:
`<slug>/<unit>: .env lacks <KEY>… (cloud <cloud>)`, or `(PROVIDER=<cloud>)`.

Each unit's OpenTofu is given its own cloud's keys and account variables, never another's, and its
own cloud's SSH sources ([`SSH_SOURCES_<CLOUD>`](#the-operators-directory), else `SSH_SOURCES`). No
deployment on several real clouds has been run yet: it is tested on two stand-ins for a cloud.

Each cloud gives a root its
account variables (contract rule 3) and passes its keys to OpenTofu in the environment, never on a
command line; logs redact every value it passes, of each cloud the command opened, of 4 characters or more (TrueNAS's endpoint and
vSphere's server too) but a setting that is no secret: vSphere's user (a name such as `root` would
blank every match) and `VSPHERE_ALLOW_UNVERIFIED_SSL` (`true` or `false`). No unit's OpenTofu sees a cloud's variables of
the operator's shell, its own cloud's or another's: every `SCW_*`, `SCALEWAY_*`, `TRUENAS_*` and `VSPHERE_*` one is
taken out of its environment before the `.env`'s are given (a provider's other settings, its API's
address among them, would send the `.env`'s key elsewhere). Neither it nor any other program
stowage-deploy runs (`stowage`, `ssh`, a release's installer, `gpg`) sees the tool's own secrets the
shell may hold for `bootstrap`: `STATE_*` and `REGISTRY_PULL_PASSWORD`. Every other variable, a
product's own among them, reaches it, but `TF_*`. Where the states and
records are kept is not the cloud's: the same keys name the store whatever the cloud
([Store](#store)).

**`scaleway`**: a zone of one region, the release disks in that region's Object Storage.

| Key | |
|---|---|
| `SCW_ACCESS_KEY`, `SCW_SECRET_KEY`, `SCW_DEFAULT_PROJECT_ID` | required: the API key and its project |
| `DISK_BUCKET` | required: the bucket of the release disks, in the region of `SCW_ZONE` |
| `SCW_ZONE` | the default location (default `nl-ams-1`); a location must be a zone of its region |

Account variables: `project`, `bucket` (the disk bucket). OpenTofu gets the key as
`SCW_ACCESS_KEY` and `SCW_SECRET_KEY`, and no other `SCW_*` setting (the root's variables give the zone
and the project) but `SCW_CONFIG_PATH`, an empty file: the operator's own Scaleway configuration
(`~/.config/scw/config.yaml`) is never read. A stopped
run's incomplete uploads of the unit's own disks are aborted at `remove`.

**`truenas`**: one TrueNAS SCALE host, a unit's VM made in one of its pools (the location).

| Key | |
|---|---|
| `TRUENAS_ENDPOINT` | required: the host's API, `wss://<host>[:<port>]/api/current`, that path exactly, no user, query or fragment (`ws://` is refused: the key would cross the network in clear) |
| `TRUENAS_API_KEY` | required: the host's API key |
| `TRUENAS_POOL` | required: the default location, a pool's name |
| `TRUENAS_PARENT_DATASET` | required: the dataset under the pool the VMs' zvols are made in (`vms/stowage`; no pool, no leading `/`, no component starting with `.`) |
| `TRUENAS_ATTACH` | required: the bridge the VMs' primary NIC attaches to (`br0`) |
| `TRUENAS_GATEWAY`, `TRUENAS_DNS` | required: the network's IPv4 gateway; its DNS servers, IPv4, comma-separated |
| `TRUENAS_INSECURE` | `true` or `false` (default), exactly: accept the host's self-signed certificate (the host's API alone); otherwise the host's certificate is checked against this machine's trusted CAs |

Account variables: `parent_dataset`, `attach`, `gateway`, `dns` (a list), `insecure` (a bool).
OpenTofu gets `TRUENAS_ENDPOINT` and `TRUENAS_API_KEY` (the truenas provider, the VM module's
steps and its stop before a destroy read them), `TRUENAS_INSECURE_SKIP_VERIFY=1` with
`TRUENAS_INSECURE=true` (the stop before a destroy reads the certificate's check from the
environment alone, not from `insecure`), and no other `TRUENAS_*` of the shell (`TRUENAS_USERNAME`,
`TRUENAS_URL`, `TRUENAS_CA_CERT`), so the `.env`'s key, host and certificate check are the only ones. A
stopped run leaves nothing on the host that no state records, so `remove` has nothing to clean.

**`vsphere`**: one vCenter, a unit's VM deployed through one of its ESXi hosts onto one of its
datastores (the location). A lone ESXi host
without vCenter is not enough (the VM module deploys an OVA). This machine reaches vCenter and the
ESXi host, each on 443: the OVA's disk is uploaded to the ESXi host itself (the vsphere provider
writes it to the URL the import's lease names, the host's), its certificate checked as vCenter's.

| Key | |
|---|---|
| `VSPHERE_SERVER` | required: vCenter's host name or address, `<host>[:<port>]` (`vc.example.com`, `192.0.2.10:8443`, `[2001:db8::10]`): a DNS name, an IPv4 address or an IPv6 one in brackets, then a port from 1 to 65535 or none (443); no scheme, path or user. A refused value is not shown in the error |
| `VSPHERE_USER`, `VSPHERE_PASSWORD` | required: vCenter's login (`deploy@vsphere.local`) |
| `VSPHERE_DATACENTER` | required: the datacenter (its name or path) |
| `VSPHERE_ESXI_HOST` | required: the ESXi host the release's OVA is deployed through (its name in vCenter) |
| `VSPHERE_CLUSTER` | the compute cluster whose root resource pool the VM runs in; unset, the ESXi host's own (a host outside any cluster) |
| `VSPHERE_FOLDER` | the VM folder, relative to the datacenter's VM folder; unset, the datacenter's root |
| `VSPHERE_DATASTORE` | required: the default location, a datastore's name: not empty, no `/`, no control character (whether vCenter has it, OpenTofu's plan says) |
| `VSPHERE_NETWORK` | required: the network (port group) the VMs' primary NIC attaches to, by name or path |
| `VSPHERE_GATEWAY`, `VSPHERE_DNS` | required: the network's IPv4 gateway; its DNS servers, IPv4, comma-separated |
| `VSPHERE_ALLOW_UNVERIFIED_SSL` | `true` or `false` (default), exactly: accept vCenter's and the ESXi host's certificates unverified (never the store's) |

Account variables: `datacenter`, `cluster` and `folder` (null when unset), `esxi_host`, `network`,
`gateway`, `dns` (a list); a product's `.env` or wiring giving a variable of one of these names
(`cluster` and `folder` included, null when unset) is refused on vSphere, as every variable the tool
gives (contract rule 3). OpenTofu gets `VSPHERE_SERVER`, `VSPHERE_USER`, `VSPHERE_PASSWORD` and
`VSPHERE_ALLOW_UNVERIFIED_SSL` (the vsphere provider reads them), and no other `VSPHERE_*` of the
shell, so the `.env`'s login is the one used: no other address (`VSPHERE_VCENTER`), no session kept on
disk past that login (`VSPHERE_PERSIST_SESSION`), no debug log, which writes it
(`VSPHERE_CLIENT_DEBUG`).

`stop` and `start` power a vSphere box as any other: its root's power resource
(terraform-stowage-vm 0.3.0 or later, `norvexlabs/stowage`'s `stowage_vm_power`) asks the guest to
shut down through VMware Tools and forces the VM off after its timeout, or starts it. From
terraform-stowage-vm 0.4.0 (provider 0.17.0) the provider does it through vCenter's API with the
`VSPHERE_*` variables above, whatever release the box runs; on 0.3.0 it runs the release's
installer, from one built by Stowage 0.61.0 or later. A root on 0.3.0 whose box is seeded from an
older release, or on a module before 0.3.0, refuses `power = "off"` at its plan: `stop` then fails
at that unit (`<slug>/<unit>: its plan failed`, the module's refusal in the run's log), nothing of
it applied, while a unit stopped before it in the stop's order stays stopped. The fix is the
product's root: one on the module 0.4.0 or later (its README); ask the product's author for a
release with one.
A change to a vSphere VM while it is stopped boots it (vSphere's update powers a VM on) and the
same apply powers it off again: change a VM while it runs.

`remove` cleans nothing on vCenter: what a create or an apply cut short (an interrupt, a lost
connection) leaves that no state records stays until it is deleted by hand:

- **a VM named as the unit** (its resource name: contract rule 10), in `VSPHERE_FOLDER` (or the
  datacenter's root), when the cut came during its deployment: vCenter refuses to make a second VM
  of that name in that folder, so the next create fails until it is gone. If
  `stowage-deploy tf <slug> <unit> [<name>] state list` lists no `vsphere_virtual_machine`, power
  the VM off in vCenter and delete it from disk;
- **a seed ISO**, `seed-<16 hex>.iso` in the datastore's `stowage/` folder, when the cut came during
  its upload: the one the state records is `tf <slug> <unit> [<name>] state show` of the box's
  `vsphere_file.seed[0]` (its `destination_file`); delete any other the unit's VM does not mount,
  in vCenter's datastore browser. `stowage/` itself is never deleted, a destroy included (the
  vsphere provider deletes no directory);
- on this machine, a seed ISO the apply built and did not upload, in the module's seed directory
  (`~/.cache/terraform-stowage-vm/seeds`, 0700): it holds the box's one-time SSH host key; delete it.

## The operator's directory

| File | Holds |
|---|---|
| `.env` | the tool's keys (below), the store's ([Store](#store)), the cloud's ([Clouds](#clouds)), and the products' keys their descriptors' `env` names. `KEY=value` lines; a line beginning with `#` is a comment, a `#` after a value is part of it |
| `stacks/<name>.yaml` | the stacks ([stack.md](stack.md)) |
| `pins/<product>.env` | one per product: `PRODUCT`, `FROM`, `VERSION`, `REVISION`, `CHANNEL`, `OPENTOFU`, `SIGNED_BY`, `INSTALLER_<box>` (box names `[a-z][a-z0-9_]*`): [Releases and pins](#releases-and-pins). A pin with `REPO` or `REF` (written when releases came from git) is refused: `pin` the product again |
| `.state/` | `STATE_STORE=local`'s records and states (`STATE_DIR`) |

The tool's `.env` keys:

| Key | |
|---|---|
| `PROVIDER` | the cloud of a unit whose stack names none: `scaleway` (default), `truenas` or `vsphere` ([Clouds](#clouds)) |
| `STATE_PASSPHRASE` | required, 16 characters at least: the key OpenTofu encrypts each state and plan with (`TF_ENCRYPTION`) |
| `STATE_PASSPHRASE_OLD` | only while the passphrase is rotated: the one the states were written with, read by `rekey` alone, which takes it out of `.env` once every state is written again (`--all`); set, every other command that opens a unit is refused, naming `rekey --all`; equal to `STATE_PASSPHRASE`, refused at load ([Rotating the state passphrase](#rotating-the-state-passphrase)) |
| `STATE_PREFIX` | the store's key prefix (default `stowage-deploy`; no space, no leading, trailing or double `/`, no `.` or `..` between them) |
| `STATE_STORE` | `s3` (default: the S3-compatible bucket `STATE_S3_ENDPOINT`, `STATE_S3_REGION`, `STATE_BUCKET`, `STATE_ACCESS_KEY`, `STATE_SECRET_KEY` and `STATE_LOCK` name) or `local` ([Store](#store)) |
| `STATE_DIR` | `STATE_STORE=local`'s directory (default `.state`, the operator directory's when relative); refused with `s3` |
| `SSH_SOURCES` | the CIDRs the boxes admit SSH from (each written masked, IPv4 `/8` or narrower, IPv6 `/16` or narrower, one at least); every apply gives them (`stop` and `start` those last given) |
| `SSH_SOURCES_<CLOUD>` | the same for the boxes of one cloud (`SSH_SOURCES_SCALEWAY`, `SSH_SOURCES_TRUENAS`, `SSH_SOURCES_VSPHERE`), in place of `SSH_SOURCES`; unset or empty, `SSH_SOURCES` is given there too, an on-premise range included: a command that applies on another cloud than `PROVIDER`'s with no such key says so on a `!` line. Another suffix is refused at load, naming those there are |
| `PUBLIC_ADDRESS` | required by `create`, `add`, `reconfigure`, `credentials`, `upgrade`, `restore` and `adopt`: this machine's address as the boxes see it, which the apply checks `SSH_SOURCES` admits (an apply from elsewhere would shut this machine out of the boxes); `lookup`: asked of `https://1.1.1.1/cdn-cgi/trace` (Cloudflare's resolver, over IPv4, which sees this machine's address) at each apply, a lookup that finds nothing warned of; `none`: not checked, said on a `!` line. Unset, the command is refused naming the three; anything else is refused at load. Each cloud a run applies on is checked, with its own two keys |
| `PUBLIC_ADDRESS_<CLOUD>` | the same as one cloud's boxes see this machine (`PUBLIC_ADDRESS_SCALEWAY`, …), in place of `PUBLIC_ADDRESS`: on premise a private address (`lookup` gives the public one), from a cloud the site's public one. Unset or empty, `PUBLIC_ADDRESS`. A refusal says to set this key when a `lookup` meets private sources alone on a cloud on premise, or a written `PUBLIC_ADDRESS` meets an `SSH_SOURCES_<CLOUD>`; for a cloud with either key of its own it names that cloud's keys. Another suffix is refused at load |
| `SSH_KEY_FILE` | the private key the boxes admit, written `~/<path>` (default `~/.ssh/id_ed25519`); its `.pub` beside it. Any other form (relative to the operator's directory, absolute, `~user/…`, leaving the home with `..`) is refused at load, naming its `~/` form when the file already lies under the home directory (`set SSH_KEY_FILE=~/<path>, the same file`), else `move the key and its .pub under the home directory and set SSH_KEY_FILE=~/<path>`; one ending in `.pub` (`set SSH_KEY_FILE=<it without .pub>`); and any, with no home directory known (`HOME` unset): `set HOME` ([Paths in the states](#paths-in-the-states)) |
| `SSH_USER` | the user on the boxes (default `ops`) |
| `RELEASE_PUBLIC_KEY_FILES` | required by `pin` and by a fetch of a package the cache lost: the release public keys (PEM files), and, for a product its GitHub workflow signs with no key, that workflow's identity (the JSON file the vendor publishes, [Releases and pins](#releases-and-pins)), comma-separated, each relative to the operator's directory, absolute or `~/…`; `~/…` with no home directory known, `HOME` unset, is refused: `no home directory is known for its ~/`), the only trust |
| `REGISTRY_PULL_USER`, `REGISTRY_PULL_PASSWORD` | the registry's pull account (given to `stowage` in a Docker configuration of its own, never an argument; unset: the operator's own Docker login, but by a credential helper that reads the `AWS_*` variables or `~/.aws`, which no unit's OpenTofu sees: give the pull account for such a registry) and to the boxes |
| `REGISTRY_CA_FILE` | a PEM file the registry's certificate is checked against besides the system's (a mirror's) |
| `STOWAGE` | the `stowage` binary: a name is looked up on `PATH` (default `stowage`); a path with a `/`, the operator directory's when relative. Before it is first run for a release, a command asks it `stowage capabilities --json` once and refuses one that does not name `release-discovery` (or has no such command): `… names no release-discovery capability (stowage capabilities): stowage-deploy needs Stowage 0.62.0 or later: install it (or set STOWAGE in .env to one)` |
| `AGE_RECIPIENTS` | the age recipients the operator's files and the backup identity are sealed for (comma-separated, 1 to 15; changed, `recipients` seals them for it, and until then a backup or seal for it is refused: [Changing AGE_RECIPIENTS](#changing-age_recipients)): post-quantum keys (`age1pq1…`, `age-keygen -pq` makes one) or classic ones (`age1…`), never both kinds (refused, naming the classic keys to replace), of the backup identity's kind ([Store](#store)). Classic keys alone are warned of, never refused, by `doctor` and once by each run that seals for them, before it writes anything sealed (`create`, whose own `doctor` leaves it to that warning, `add`, `reconfigure`, `restore`, `remove`, `backup`, `upgrade` backing up first, `rekey`, `backup import`): `AGE_RECIPIENTS holds classic age keys alone (age1…): what is sealed for them … opens to a quantum computer later; post-quantum keys (age-keygen -pq makes one) go to a new store, …` |
| `AGE_IDENTITY_FILE` | the age identity that opens them (default `~/.config/sops/age/keys.txt`) |

With `AGE_RECIPIENTS` set, every file `.env` names that is sealed with the operator's files
(`SSH_KEY_FILE`, always `~/…`; `RELEASE_PUBLIC_KEY_FILES`, a product's `operator_file` key) is written relative to
the operator's directory, inside it, or as `~/…`, since another machine's `bootstrap` writes the
files back there. One written otherwise (absolute, or leaving the operator's directory with `..`)
cannot be sealed: `backup` refuses it (`not backed up: the operator's files …`, naming every such
key), and the commands that seal after their changes (`create`, `add`, `reconfigure`, `restore`,
`remove`) warn of each, before they change anything, then go on: the tool's keys and every recorded
deployment's products' keys as they begin, a product a `create` makes its first unit of as that
unit is opened.

### Paths in the states

Every OpenTofu run of a unit is given `SSH_KEY_FILE` as `STOWAGE_PRIVATE_KEY_FILE` too (the shell's
own is never passed on). A root whose install leaves `private_key_file` out, which needs
terraform-provider-stowage 0.24.0 or later, keeps no key path in its state; the first `reconfigure`,
`stop` or `start` with it takes the old one out, in place. What follows is for the others.

A unit's state keeps two paths of the operator's machine, and every operator's runs read them
from it: the SSH key the boxes' installs log in with (the root variable `ssh_key_file`, which a
refresh uses as the state holds it) and the directory a release's disk is written into
(`disk_dir`). `ssh_key_file` is given as `.env` writes `SSH_KEY_FILE` (`~/…`), which reads the same
on every operator's machine: each one's ssh expands it to its own home, where `bootstrap` writes the
key back. `disk_dir` (`<cache>/disks`) is given as `~/…` when the cache lies under the home
directory, as it is otherwise; with the cache at another place on another machine (another
operator's directory, `STOWAGE_DEPLOY_CACHE`), that machine's plans update it in place, which
reaches no box.

A state written by stowage-deploy 0.3.0 or earlier holds the creating machine's absolute paths:
another machine's refresh fails (`ssh` cannot load that machine's key). Run `reconfigure <slug>`
once from the machine that made the deployment: its plan updates the installs'
`private_key_file` and the disk directory in place (nothing runs on the boxes), and the state
keeps the new form from then on. `stop` and `start` take those updates too (contract rule 5), and
`remove` applies them with its protection lift, so a unit stopped before is started as it is. Never
save another machine's path with `tf … apply -refresh=false`: the first machine then fails instead.

The operator's directory holds secrets in clear: `.env`, the options' operator files (such as a
generated password, named by the descriptors' `operator_file`; written 0600), the SSH key when it
lies there, and `STATE_STORE=local`'s `.state/` (0600 files in 0700 directories). Keep `.env` and
the key 0600 too (stowage-deploy writes neither). An operator's directory kept in git ignores them
(`.gitignore`: `.env`, each operator file's name, `.state/`, `.cache/`); the store keeps the sealed
copy.

The binary reads, besides `.env` (a path given as `~/…` is the home directory's, as there): `STOWAGE_DEPLOY_HOME`, the operator's directory (default: the
first directory from the working directory up holding `.env` or `.env.example`, else the working
directory); `STOWAGE_DEPLOY_CACHE`, the cache (default `.cache` in the operator's directory);
`NO_COLOR`, `ACCESSIBLE` and `TERM` ([Plain and styled output](#plain-and-styled-output)).

`.cache/` (git-ignored): the products' OpenTofu packages (`.cache/roots/<digest>/`, one per
package, its files read-only), the working copies units run in (`.cache/work/<key>/`: below),
OpenTofu's data per unit (`.cache/tofu/<slug>/<unit>…`), disks, the
runs' logs, and the spool (`.cache/spool/`, 0700) archives pass through. Each log's first line is
`# stowage-deploy slug=… unit=… run=…`, which `logs` reads.

## Releases and pins

A product's roots come from its release in the registry alone: the release ships them as a signed
OpenTofu package (`<prefix>/<name>-opentofu`, which Stowage's `ship` publishes), and
stowage-deploy takes it with Stowage's `stowage fetch`, which checks the release's signature with
the keys `RELEASE_PUBLIC_KEY_FILES` names and unpacks the package by the digest the signed
manifest names. stowage-deploy runs `stowage` (`STOWAGE`) with `--key` for each key,
`--registry-ca` for `REGISTRY_CA_FILE`, `--json`, and the pull account in a Docker configuration
of its own (`DOCKER_CONFIG`: a 0700 directory holding the account for the registry's host alone,
removed after the run; never an argument); without `REGISTRY_PULL_USER`, the operator's own
`docker login`. Its refusal (exit 3) is shown with its reason and fix: among them a release that
needs a feature this `stowage` lacks (Stowage 0.65.0 or later reads a release's `needs` before the
rest of it), which `pin`, `doctor` and every run refuse naming the Stowage release that reads it —
stowage-deploy never compares Stowage versions itself. An answer of a format
other than 1 or 2 (Stowage's machine interface: 2 from Stowage 0.64.0, whose documents
stowage-deploy reads as format 1's) is refused with "upgrade stowage-deploy"; a box's `describe`
and `status` (`check`) alike.

A product may sign its releases with its GitHub workflow and keep no key (Stowage's
`cosign-keyless`). Its vendor then gives a JSON file, the workflow's identity
(`{"kind":"github-workflow",…}`: the repository by name and number, the workflow's file, the form of
its tags), named in `RELEASE_PUBLIC_KEY_FILES` or given to `init --key` as a key is. It needs a
`stowage` that names `keyless-identity` (0.76.0 or later), else the first command that takes a
release is refused, naming it. To follow a product from its key to its workflow: upgrade
stowage-deploy to 0.10.0 or later on every machine sharing the store, add the identity beside the
key, pin a release the workflow signed whose package takes identities (below), upgrade every
deployment to it, then take the key out; `doctor` fails on a pin or a deployed unit whose release no
key left in the list signs. Keep the key as long as a backup set made at an older release may be
restored: its units are made at the releases it records.

A product's roots are given the public keys alone, unless its descriptor says `workflow_identities:
true` ([descriptor](descriptor.md)): their provider then takes an identity
(`terraform-provider-stowage` 0.22.0 or later). So an identity listed for one product never reaches
another's root whose provider refuses it. With identities alone in the list, a product whose
descriptor does not say so is refused, naming both, before a create or an upgrade changes anything; `doctor` refuses it too, and a run at a release a
workflow signed whose roots are not given its identity says so.

`pins/<product>.env` holds the release a product's units are made at and upgraded to; `pin`
writes it and nothing else does:

| Key | |
|---|---|
| `PRODUCT` | the product |
| `FROM` | the installer repository whose release ships the package (`<prefix>/<name>-installer`), what `stowage fetch` takes |
| `VERSION`, `REVISION`, `CHANNEL` | the release taken |
| `OPENTOFU` | its package by digest, `<prefix>/<name>-opentofu@sha256:…`, as the signed manifest names it |
| `SIGNED_BY` | what signed it: `sha256:` of the DER public key, or the release workflow's name, `https://github.com/<owner>/<repository>/.github/workflows/<file>@refs/tags/<tag form>` |
| `INSTALLER_<box>` | each box's installer by digest, from `stowage resolve` |

A package is unpacked once per digest into `.cache/roots/<digest>/`. A unit whose package is not
there (another machine, a cleared cache) has it fetched again by its pin's `FROM`, version,
revision and channel (`--allow-yanked`: a release yanked since it was pinned is still taken for
the deployments made at it; `pin` never pins a yanked one), and refused unless the release
still names the pinned package. A published package holding what a working copy would leave out
(what Stowage never packages: a `.terraform`, `.terraform.d` or `.git` directory, a state, variable
values `*.tfvars[.json]`, backend settings `*.tfbackend`, the CLI's configuration, a crash log or
an override file) is refused, by `pin` and at each run, never run without it. A unit runs
in a working copy of its package, `.cache/work/<digest>[-local]/` (`-local` with
`STATE_STORE=local`: it holds the deployer's `backend_override.tf`), made once, whole, and shared
by every deployment's runs, two at once included; the root contract is checked on the package
itself. OpenTofu's `init` takes the package's lock file as it is (`-lockfile=readonly`). A unit moves to its product's pin only by `upgrade`, which moves it when
the pin names another release: version, revision, channel, signer, package or installer. Different products upgrade separately.

### Updating a deployment

A product's pin is one for the operator's directory: every deployment of the product is made at
it and upgraded to it. Each unit records the release it runs (its `pin` in `deployment.json`), so
deployments may be at different releases, but the only one `upgrade` moves them to is the
product's pin: `upgrade` takes no version, and `pin` is what chooses it. Updating is two
steps, choose then apply:

```sh
stowage-deploy releases alpha                   # read: what is newer than the pin on its channel
stowage-deploy changelog alpha --to 1.3.0       # read: what changes from the pin to 1.3.0
stowage-deploy pin alpha 1.3.0                  # choose: the changelog shown, fetched, signature checked, pins/alpha.env written; no deployment touched
stowage-deploy list                             # ↑: the deployments not at the pin
stowage-deploy upgrade acme-test                # apply to one: a backup set first, then each unit that moves
stowage-deploy check acme-test
stowage-deploy upgrade --all --product alpha    # then the others
```

Between the two steps, a `create` (or `add`) already makes its units at the new pin. A deployment
left behind stays at its release, shown `↑`, until it is upgraded; it cannot be moved to another
release than the pin. `upgrade` never goes back (the boxes refuse a release that does not come
after theirs): a deployment is taken back by `restore <slug> --set <time>` of the set the upgrade
made first, which replays it at the set's release. `pin` of the earlier version moves the pin
back for the deployments made or upgraded afterwards.

For development, `--product P --root-dir <path>` points a product's units at a local package
directory (the product's `opentofu.dir`, holding its `stowage-deploy.yaml`): nothing is fetched,
the units run in a working copy of it, `.cache/work/dev-<digest of the copy>[-local]/` (a
directory edited gets a new one; the old ones are read no more, and `.cache/work/dev-*` may be
removed whenever no run is going), which never takes what a published package may not hold (above;
an override file in a root breaks the contract and is refused), a link copied as the file it names
(a link to a directory, or to nothing, is refused); `init` may complete its lock file there. A deployment made that way is marked in
`deployment.json` (`dev.root_dir`), and its `upgrade`, `restore` and `adopt` are refused.
