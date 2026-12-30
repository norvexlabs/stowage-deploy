# stowage-deploy: design

What stowage-deploy is built on, and why. What it does and how to use it is in the reference
([README](../README.md) and the pages it links); this page is for contributors.

## Layers

```
stowage-deploy                       deployment = units of a stack; state store; backups; checks
  │ reads                             product descriptors, stacks (data)
  │ runs                              OpenTofu on each unit's root module, in its product's pinned package
  │ calls over SSH / locally          <short>-stow … --json  (Stowage's machine interface)
product root module (each product)   composition: its boxes, their wiring, product variables
  │ calls
terraform-stowage-vm                 the cloud-agnostic core (seed, install, box output)
  │                                   modules/<cloud>: nested modules (image, address, server, firewall)
terraform-provider-stowage           stowage_vm_seed, stowage_vm_install
```

## Terms

OpenTofu's: root module, child module, nested module. Terragrunt's: unit, stack. stowage-deploy's
own names only where neither has one.

- **Product**: a Stowage product whose release ships an OpenTofu package (its root modules and
  its descriptor).
- **Unit**: one root module of one product, with its own state. A repeated unit's instances are
  separate state keys, never OpenTofu workspaces.
- **Stack**: which units make a deployment, in the operator's directory.
- **Deployment**: one slug, one instance of a stack.
- **Box**: one `stowage_vm_install` in a unit, possibly not made yet (reserved).

## Decisions

| Decision | Why |
|---|---|
| The tool knows no product | a product's needs are data in its own package (descriptor, roots); anything else is a Stowage verb or a generic rule here, never a special case |
| A release is talked to only through Stowage's machine interface (`--json`, over SSH or with the box's `ctl_path`) | documented and versioned for programs; no Stowage logic is copied; a reader refuses an unknown `format` |
| No Go module shared with Stowage | Stowage's `internal/` is deliberate: a missing capability becomes a machine-interface verb in Stowage |
| Releases come from the registry alone: `stowage fetch` and `stowage resolve`, pinned by digest | the release's signature, checked against the operator's keys, vouches for the roots and the installers; a git source or archive would bypass it |
| Versions are opaque | only Stowage's release scheme validates and orders versions; stowage-deploy compares pins for equality, and an install refuses an older release itself |
| What is newer is Stowage's answer | `releases`, `changelog` and `pin`'s changelog read `stowage resolve --after`: Stowage lists and orders the signed releases after the pin; stowage-deploy never orders them |
| A minimum Stowage by name | stowage-deploy needs `stowage capabilities` to name `release-discovery`, never a Stowage version compared: the same rule as the module's `vsphere-power` |
| `init` pins before it writes `.env` | a run that fails leaves no `.env`, so it is run again as is; `.env` is written once, whole, with every key the pinned descriptor names |
| A deployment another tool made is marked `carried` in its record, and only `adopt` runs it | the carried release need ship no package; adopt plans each unit at its product's pin and refuses any destroy or any input the installs run with that the plan would lose |
| `SSH_KEY_FILE` is `~/…` alone, given to OpenTofu as written; `disk_dir` as `~/…` when under the home | a provider's refresh sees only the state, and the install's state keeps `private_key_file`: a path of one machine (absolute, or the operator's directory's) fails on every other, while `~/` is each machine's ssh's to expand, where `bootstrap` writes the key back. terraform-provider-stowage 0.24.0 reads the key from the environment, which every run gives it (`STOWAGE_PRIVATE_KEY_FILE`); the rule stays while a root that writes the path to its state is supported |
| One VM module per cloud, shared by every product | the VM's OpenTofu is written once |
| The provider comes from a filesystem mirror the tool fills, verified against the provider's signing key | the canonical OpenTofu mechanism, with no manual step |
| The store is apart from the clouds: one for every deployment, named by its own `STATE_*` keys, never by `PROVIDER` | OpenTofu configures a root's backend and its providers apart, each with its own credentials, so a unit's state may sit in any store; a store that followed the cloud would move when `PROVIDER` changes, and could not hold a deployment whose units are on several clouds; `bootstrap` needs the store alone, no cloud's key; the store may have a key of its own, with rights on its bucket and nothing else. A root's backend block is the store's kind, `s3`, on every cloud. The key goes by the environment: OpenTofu writes what `-backend-config` gives to its data directory and to plan files |
| Every `AWS_*` variable of the operator's shell and every registered cloud's (`SCW_*`, `SCALEWAY_*`, `TRUENAS_*`, `VSPHERE_*`) are kept from every unit's OpenTofu, and the home directory's AWS, Scaleway and OpenTofu CLI files are not read | the S3 backend and the providers read many settings beside the key (a profile, an endpoint, an API's address, a customer encryption key): a list of names lets the one it misses change how the states are read and written, or send the `.env`'s key to another host |
| The record holds a cloud and a location for each instance, always written, none for the deployment | what a run opens is one instance, with its own cloud's root and location variable: a deployment's value beside the units' would be a second answer, to be kept in step with them |
| `deployment.json` and `set.json` have a format each | a change to one would make an older stowage-deploy refuse the other for nothing: a set is kept long after it is written, and read by whichever stowage-deploy restores it |
| A unit runs on the cloud its record holds; `PROVIDER` is only the default for a new one | the record is where the boxes are: a run that followed `PROVIDER` or an edited stack would plan them destroyed on one cloud and made on another. A stack that says otherwise is refused with the commands that move the unit, never followed |
| A cloud is configured by the run that applies a unit on it, before it changes anything; every other unit is read on its state alone | stopping or removing a box on one cloud must not need another's key, and a deployment half made for a key missing from the start is refused instead. States are in one store, so reading them needs no cloud |
| Each cloud's SSH sources and this machine's address have keys of their own, the plain ones standing for a cloud without | the same machine is a private address to the on-premise boxes and a public one to a cloud's: one list for both would open the cloud's boxes to a private range |
| Of two units that would give one box the same kit entry, the first in the stack's order gives it | a box joins one issuer; the last one written would win unseen |
| `rekey` opens a unit on its state alone, with no cloud | the states of every cloud are in one store: a rotation refused for a deployment of another cloud could not be ended |
| State encryption through `TF_ENCRYPTION`, key provider and method named `pbkdf2.state` and `aes_gcm.state` | the canonical channel; roots carry no passphrase variable; a state carried from another tool opens with the same names |
| A passphrase rotation writes each state twice, under `state_next` then `state` again, with `state pull` piped into `state push`, while every other command is refused | a state opens only under the key provider name it was written with, so the old passphrase must keep `state` while the new one writes; a second pass gives the fixed name back. A pull and push rewrites a state without planning, applying or needing variables (an apply would also apply what changed since); OpenTofu writes a state read through a fallback even when nothing changed. Refusing the rest keeps a state half rotated from meeting a run that opens it with one passphrase |
| Ordering units and passing outputs is the tool's own, with Terragrunt's semantics | Terragrunt does not carry ephemeral kit codes between applies, a question per plan, or backups over SSH |
| Secrets reach OpenTofu only as `TF_VAR_*` or a 0600 var-file | `-var` shows in the process list |
| Names are read from each box's release, never derived | the release serves them |
| Restore keeps addresses and replays no step | a restore is `-replace` of each `remake` address from the box's export; an address's destroy is never planned |
| A remove's protection lift applies protection changes alone: the whole plan when it does nothing else, else `-target` of what it lifts with the updates in place that plan holds; a protected object the plan would destroy or replace (a deposed one included), or a targeted plan that would create, replace, destroy or forget anything, is refused naming the `tf` command that clears it. A protection is a `deletion_protection` attribute, by name | a box whose install failed would fail the same way when made again, so `remove` would never reach its destroy; what the lift does not apply is the destroy's, which a protection alone refuses. Targeting what it lifts names exactly what is applied: drift updated in place rides along, as the whole-unit lift applied it, but nothing is made again, destroyed or forgotten with it. A tainted install's destroy reads the protection its state holds, so lifting it means untainting it; a deposed object is never updated by an apply, so its protection never lifts and only `state rm` (forgetting its address whole) ends it; what a targeted lift would make is applied alone first with `tf … apply -target` (`tf` gives what a run gives, the record's kits included; the unit's whole apply would also try again what failed), else the targets needing it are forgotten. Each changes the state or forgets a box, so it is the operator's, named, never the tool's before its plan is confirmed. Any boolean turned off is not a protection: a trigger replaced by the lift is no reason to refuse it |
| A box's backup is restored with its proof required; unchecked only on the operator's word (a question, or `--unrecorded`, never `--yes`), asked before anything changes when the set shows none (no seal in the archive, no key in the export), else once the box says so | a dump's statements run with the migrate role's rights, so a changed backup is code run on the box: whoever can write the store is not trusted with it. `--yes` confirms plans, which say nothing of a backup. Asked only once the box refused, the deployment would be down and empty by then, or new machines billed without data; a seal made with another key is left to the box, though the run holds both the seal and the key: checking it here would be a second implementation of Stowage's seal format, to keep in step with every release's. A yes is of the boxes its question named, in that run: not recorded, and not in the command a stopped run prints, which would load another box's changed backup unasked; only the flag, given, says yes for all. Stowage's `restore` exits 1 for a missing proof as for any failure and has no `--json`, so its message is matched whole, on the last line, for the known reasons alone: a wording not known is a failure reported, never a question |
| A deployment is made again from a set, never from another tool's states | `backup import` turns another operator's archives and exports into a set (re-encrypted, at the product's pin); `create --from-set` makes the boxes from their exports and restores them, so no carried state, input or moved block is kept |
| An archive passes through a spool file of the cache whose name is removed as it is made, and the store and SSH stream it | a backup can be larger than the memory of the operator's machine; a file with no name is freed by the system however the run ends (no signal handler to trust, no sweep that could race another run), and its size, known before an upload, lets the S3 client upload it in bounded parts; a stream is stopped when idle rather than after a fixed time, so a large backup is not cut |
| A store's age keys are of one kind, post-quantum or classic, and its backup identities keep the kind the first was made with | age encrypts a file to one kind alone (a classic key would open a post-quantum file to a quantum computer), as Stowage refuses the mix; a new identity is made of the store's kind, so the store's sets and its keys stay one kind: a store of the other kind takes the deployments over by import |
| A recipient removed makes a new backup identity; the one before is retired, kept sealed with the current one; a recipient added keeps it. The keys the sealed objects are sealed for are recorded, and a backup or seal for others is refused until `recipients` | re-sealing cannot take back a key already opened, so the backups after a removal go to an identity the removed operator never held; the old one still opens the sets made before, which the removed operator could read anyway. A restore tries each identity on a box's first object rather than a set naming its own: every set, an older one included, is found the same way. Without the record, an operator whose `.env` still names a removed key would encrypt the next backup to it, or seal the operator's files for it, unseen. A store whose keys were never recorded cannot tell an addition from a removal, so it is treated as a removal: a spare identity costs nothing |
| The operator's lock serializes `recipients` with every seal of the operator's files, its writes ordered retired identities, identity, public key, record | two runs re-sealing at once would lose one's keys (last writer wins), and a seal checked against the record before `recipients` changed it would land after; the order leaves every identity sealed in the store wherever a run stops, and the record changes last, so the next run does the whole change again |
| SSH trusts the pinned host key alone, with the provider's options | never trust on first use; no other source of trust can stand in for the state's key |
| `ssh` is the operator's session through the same ssh command line as every run (only `-t` and the command differ), and takes no lock | an operator who reached a box with their own ssh would trust it on first use or keep its key in their known_hosts, where a box made again later at the same address fails or, worse, a stale entry is trusted; one option list keeps the session's trust from drifting from the runs'. A session reads the states alone, as `show` and `check` do, and may stay open for hours: a lock would hold every other run off the deployment meanwhile |
| The checks run on each plan's JSON, before anything is applied | they hold before the first state exists |
| The descriptor stays data, plus one KEY=VALUE command per box | anything more is a Stowage verb or Go in the tool |
| A long-lived secret a root needs is a secret option kept in an operator file (generated there, or taken from a set's exports), given as `TF_VAR_*` on every run; a root writes no sealed file of its own | the operator files are sealed for `AGE_RECIPIENTS`, so an operator taken out of them loses it at the next seal, which a credential kept in a state behind the shared `STATE_PASSPHRASE` would not; one place keeps it, and a restore puts back the value the restored boxes hold |
| `--input` keys are checked for their form alone; the release's inputs are the provider's to check | the release's `describe` is read on a running box, or by the provider at plan, never before a first create; the provider refuses an unknown or secret key before anything runs, so a second list here would be a second rule to keep in step |
| A deployment's lock is a conditional create in the store, taken before the record is read, its holder named, taken away by hand | the store is the one thing every operator's machine shares; a run killed leaves its lock, and only the operator knows that run is gone: no lease guesses it |

## Risks

| Risk | Mitigation |
|---|---|
| A product's need leaks into the core | the fictional products under `testdata/products/`; each need becomes descriptor data or a Stowage verb |
| The shared module breaks a product's plan | `moved {}` blocks; `tofu test`; `adopt` refuses destroys |
| A kit code or an ephemeral key leaks | memory and `TF_VAR_*` only; the leak and process-list tests |
| An interrupted create loses a kit | handoffs can be issued again (contract rule 9), and a run resumes |
| Restore loses an address | contract rule 7: `-replace`, never a destroy |
| A root drops a destroy-time step its state holds (a provisioner leaves with its block: OpenTofu destroys the object without it) | a remove whose destroy would destroy such a `terraform_data` or `null_resource` is refused before any unit is lifted or destroyed (a restore's plan is held by rule 7); an ordinary apply drops it first, and a product release that drops a step destroys nothing else in that apply (the contract's). The state records no provisioner, so the two step types are what is checked: a provider resource's own destroy provisioner is not (a root keeps a step on a `terraform_data`) |
| Stowage's machine interface changes | readers refuse an unknown `format`; the readers and the tests' fake box are checked against Stowage's machine objects (`test/stack-sync.sh`) |
