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
| A deployment another tool made is marked `carried` in its record, and only `adopt` runs it | the carried release need ship no package; adopt plans each unit at its product's pin and refuses any destroy or any input the installs run with that the plan would lose |
| One VM module per cloud, shared by every product | the VM's OpenTofu is written once |
| The provider comes from a filesystem mirror the tool fills, verified against the provider's signing key | the canonical OpenTofu mechanism, with no manual step |
| State encryption through `TF_ENCRYPTION`, key provider and method named `pbkdf2.state` and `aes_gcm.state` | the canonical channel; roots carry no passphrase variable; a state carried from another tool opens with the same names |
| A passphrase rotation writes each state twice, under `state_next` then `state` again, with `state pull` piped into `state push`, while every other command is refused | a state opens only under the key provider name it was written with, so the old passphrase must keep `state` while the new one writes; a second pass gives the fixed name back. A pull and push rewrites a state without planning, applying or needing variables (an apply would also apply what changed since); OpenTofu writes a state read through a fallback even when nothing changed. Refusing the rest keeps a state half rotated from meeting a run that opens it with one passphrase |
| Ordering units and passing outputs is the tool's own, with Terragrunt's semantics | Terragrunt does not carry ephemeral kit codes between applies, a question per plan, or backups over SSH |
| Secrets reach OpenTofu only as `TF_VAR_*` or a 0600 var-file | `-var` shows in the process list |
| Names are read from each box's release, never derived | the release serves them |
| Restore keeps addresses and replays no step | a restore is `-replace` of each `remake` address from the box's export; an address's destroy is never planned |
| A deployment is made again from a set, never from another tool's states | `backup import` turns another operator's archives and exports into a set (re-encrypted, at the product's pin); `create --from-set` makes the boxes from their exports and restores them, so no carried state, input or moved block is kept |
| An archive passes through a spool file of the cache whose name is removed as it is made, and the store and SSH stream it | a backup can be larger than the memory of the operator's machine; a file with no name is freed by the system however the run ends (no signal handler to trust, no sweep that could race another run), and its size, known before an upload, lets the S3 client upload it in bounded parts; a stream is stopped when idle rather than after a fixed time, so a large backup is not cut |
| A store's age keys are of one kind, post-quantum or classic, and its backup identity keeps the kind it was made with | age encrypts a file to one kind alone (a classic key would open a post-quantum file to a quantum computer), as Stowage refuses the mix; the identity opens every set the store holds, so it is never replaced: a store of the other kind takes the deployments over by import |
| SSH trusts the pinned host key alone, with the provider's options | never trust on first use; no other source of trust can stand in for the state's key |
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
| Stowage's machine interface changes | readers refuse an unknown `format`; the readers and the tests' fake box are checked against Stowage's machine objects (`test/stack-sync.sh`) |
