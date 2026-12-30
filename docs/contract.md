# The root contract (v1)

What a product's OpenTofu root module must do to be run by stowage-deploy. A root that meets it
is run as a **unit**. Each `stowage_vm_install` in it is a **box**.

The shared modules in `terraform-stowage-vm` meet rules 4 to 7 for their box, so a root built on
them only composes boxes and outputs `boxes`.

## 1. Backend

The root declares one empty backend block, of the kind of the operator's store, whatever cloud the
root is for:

```hcl
terraform {
  backend "s3" {}   # the store is S3-compatible, and no cloud's: another kind is refused
}
```

stowage-deploy gives the rest by partial configuration: `tofu init -reconfigure
-backend-config=<file>`, with the bucket, the key `<prefix>/<slug>/<unit>[.<name>].tfstate`, the
region, the endpoint and the lock; the store's credentials are in OpenTofu's environment alone, as
`AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`. Those two are the store's in every root, and the
operator's AWS files and other `AWS_*` variables never reach it: a root with an `aws` provider is given
that provider's credentials, region and endpoint by variables (a secret `.env` key of the
[descriptor](descriptor.md)), never by the environment, where the provider would sign with the
store's key.

The root holds no override file and names no bucket or key. With the states kept on the
operator's machine (`STATE_STORE=local`, [operations](operations.md#store)),
stowage-deploy writes its own `backend_override.tf` (`backend "local" {}`) into the unit's working
copy of the package, and `-backend-config` gives the state's file.

stowage-deploy runs each unit in a working copy of its product's package, made once per package,
with its own `TF_DATA_DIR`: one copy is shared by every deployment and every instance of a
repeated unit, the rules are checked on the package itself, and its `.terraform.lock.hcl` is taken
as it is (`init -lockfile=readonly`).

## 2. State encryption

stowage-deploy gives the encryption through `TF_ENCRYPTION`:

```hcl
key_provider "pbkdf2" "state" { passphrase = "<STATE_PASSPHRASE>" }
method "aes_gcm" "state"      { keys = key_provider.pbkdf2.state }
state { method = method.aes_gcm.state, enforced = true }
plan  { method = method.aes_gcm.state, enforced = true }
```

The names `pbkdf2.state` and `aes_gcm.state` are fixed: they are part of the metadata of every
state written. `rekey` alone writes a state under `pbkdf2.state_next` between its two passes, through
`TF_ENCRYPTION`: a root's own block is never changed. A root declares no `encryption` block, or exactly this one. It never declares a
passphrase variable.

Reason: the state holds the seed's one-time SSH host key (its private half), every input and every
address.

## 3. Variables

stowage-deploy gives these variables, **by these names**, to a root that declares them (and only
then):

| Variable | Type | Meaning |
|---|---|---|
| `slug` | string | the deployment's name, shared by its units |
| `unit_name` | string | the instance's name, for a repeated unit only |
| `power` | `"on"` \| `"off"` | every box of the unit |
| `ssh_sources` | list(string) | CIDRs SSH answers from: `SSH_SOURCES_<CLOUD>` of the unit's cloud, else `SSH_SOURCES`; never null, never empty |
| `ssh_key_file`, `user` | string | the operator's SSH key (`~/…`, as `.env` writes it), which the root gives the install's `private_key_file` as given, never expanded (ssh expands it on each machine: rule 5 compares the two), or leaves out there with terraform-provider-stowage 0.24.0 or later: every OpenTofu run of the unit gets it as `STOWAGE_PRIVATE_KEY_FILE`, which that provider reads, and the state then holds no path; and the VM's SSH user |
| `deletion_protection` | bool | true, except while a restore or a remove lifts it |
| `installers` | map(string) | box name → installer image by digest |
| `release_version` | string | the release the boxes run |
| `secret_inputs_version` | number | raised to give the secret inputs again (`credentials`) |
| `backup` | object | where and how the boxes back up (the product's backup settings) |
| `secrets_export` | map(string) | box name → its secrets export, at a restore or a create from a set only; null otherwise |
| `restore_pending` | bool | true from a restore's apply (or a create from a set's first apply) until its backup is restored |
| `registry_pull_user`, `registry_pull_password` | string | the release registry's pull account (the root's `stowage` provider block) |
| `release_public_key_files` | list(string) | the keys the unit's release is checked against (the root's `stowage` provider block, each file's content an entry of `public_keys`): the public keys alone, or with the release workflows' identities when the descriptor says `workflow_identities: true` ([descriptor](descriptor.md)), which the provider takes from 0.22.0 |
| `disk_dir` | string | where a release's disk is written before its image is registered: `~/…` when it lies under the operator's home directory |
| `stack_ipv6` | bool | the unit's `stack_ipv6` in the stack, recorded before the unit is first planned and given from the record on every run, not given when recorded left out ([stack.md](stack.md#stack_ipv6)): IPv6 on the boxes' stacks apart from their links, which the root gives its boxes' `stack_ipv6` (`terraform-stowage-vm` 0.7.0 or later). Given to a root that does not declare it, refused |
| `inputs` | map(string) | the release's inputs `--input` and a template gave the unit, as recorded; `{}` when none. The root gives them to its installs' `inputs`, whose provider refuses a key the release declares no input for, or a secret one, at plan |
| the cloud's account variables | | those of the unit's own cloud alone, as the cloud's provider in stowage-deploy names them (Scaleway: `project`, `bucket`; TrueNAS: `parent_dataset`, `attach`, `gateway`, `dns`, `insecure`; vSphere: `datacenter`, `cluster`, `esxi_host`, `folder`, `network`, `gateway`, `dns`, the cluster and the folder null when unset: [operations.md](operations.md#clouds)) |
| the location variable | string | its name from the product descriptor (`location_var`: one for every cloud, or the cloud's) |

Every other variable belongs to the product and is given through its descriptor.

- **Plain values** go in a 0600 `.tfvars.json`; **secret, sensitive and ephemeral values** only as
  `TF_VAR_*`. Nothing is given as `-var`, which shows in the process list. Logs and errors redact
  every secret value of 4 characters or more.
- No `*_override.tf` file is accepted in a root; an `encryption` block declares only
  `pbkdf2.state` and `aes_gcm.state`; `STATE_PASSPHRASE` has 16 characters or more.
- **Ephemeral variables** are given again to the apply of a saved plan, which keeps only their
  names.

## 4. The `boxes` output

```hcl
output "boxes" {
  value = {
    <box> = {
      made          = bool          # false: reserved (address, no VM yet)
      address       = string        # public address, reserved before the VM
      user          = string
      host_key_line = string        # the VM's SSH host key, one known_hosts line
      short_name    = string        # <short>-stow on the VM
      version       = string        # the release it runs
      names         = list(string)  # its DNS names, as its release serves them (the install's domains)
      ctl_path      = string        # <short>-stow for the machine that ran the plan
      server        = string        # the resource address a power change changes
      remake        = list(string)  # every resource address a restore replaces
    }
  }
}
```

`server` and `remake` are resource addresses written by the root or the module as literal strings,
treated as opaque by stowage-deploy. `remake` holds everything a restore makes again: the server,
the install, the seed, the image or disk, and every create-time gate (one that starts a server at
its first boot whatever `power` says, a root's own gate). With `terraform-stowage-vm`, the module
writes those addresses: [its box](https://github.com/norvexlabs/terraform-stowage-vm#the-box).
`remake` never holds a gate that would re-check stock or size at a restore. It never holds the
reserved address or its DNS record.

A **reserved** box (`made = false`) has its `address` and `names`. Its `server`, `host_key_line`,
`short_name`, `version` and `ctl_path` are null, and its `remake` is empty.

`ctl_path` is known from the box's first apply on: the provider records it, and a refresh fetches
the installer again on a machine whose cache lacks it. stowage-deploy refreshes before a `take`.

## 5. Power

One `power` variable powers every box of the unit. A power change is planned with
`-refresh=false`, and refused when the plan changes anything other than the unit's `server`
addresses, with three exceptions, each reaching no box: a box's `stowage_vm_install` updated in
place whose `power` and `private_key_file` alone change, to the plan's `power` and
`ssh_key_file`, nothing in it unknown until the apply (the key file moves when a state keeps
another machine's path, or to null when the root's new release leaves it to the environment); a `stowage_vm_seed` updated in place whose `ctl_path` alone changes,
nothing in it unknown, a box's or not: the provider plans the installer of the machine planning at
every plan, `-refresh=false` included (another operator's machine, a cache emptied); and a
`terraform_data` a box's `remake` names, updated in place whose `input` alone changes, to the
plan's `disk_dir`, its `output` alone unknown (the VM module's disk directory, which another
operator's cache may place elsewhere). The root gives the install (`norvexlabs/stowage` 0.14.0 or later)
the power its server is given: what the install does with it is
[`stowage_vm_install`'s `power`](https://github.com/norvexlabs/terraform-provider-stowage/blob/main/docs/resources/vm_install.md).

## 6. Deletion protection

A box's install refuses destroy and replace while `deletion_protection` is true. stowage-deploy
reads a resource's protection by that name alone: a `deletion_protection` attribute at any depth
of its values (the provider's installs hold it at the top). A restore and a remove lift it with an
apply of the whole unit with `deletion_protection = false` when it does nothing else: every change an
update in place turning a `deletion_protection` from true to false (and values the provider computes
again). Otherwise the lift
applies protection changes alone, with the updates in place they need. A refusal comes before
anything of that unit is applied; in a whole deployment's remove, the units after it in the stack
are lifted first (reverse order) and stay lifted, the error naming them:

- a plan that destroys or replaces an object the state holds protected is refused: one tainted (an apply that made it failed) is untainted by
  `stowage-deploy tf <slug> <unit> [<name>] untaint '<address>'`, then lifted in place; another
  (its destroy, a replacement its configuration forces, or a deposed object: one a
  create-before-destroy replacement left behind, which no apply lifts) is taken out of the state
  by `stowage-deploy tf <slug> <unit> [<name>] state rm '<address>'`: OpenTofu forgets it, a
  deposed object with its current one, and what they made is the operator's to delete by hand;
- otherwise it is planned again with `-target` of each resource it updates in place turning its
  protection off (none: nothing is applied). That plan's updates in place (a target's, or what
  `-target` takes with it: an input changed since the unit's last apply) are applied with the
  lift, shown in its plan. One that creates, replaces, destroys or forgets anything (a target's
  dependency the state lacks, made again) is refused, naming that change and the way out: apply
  it alone first (`stowage-deploy tf <slug> <unit> [<name>] apply -target='<address>'…`, which a
  remove under way allows; given what a run gives, it makes that alone, where the unit's whole apply would also try what failed; never a target's own change, which its protection refuses),
  or, when it cannot be made, take each target the state records as needing it out of the state
  (`tf … state rm`, forgotten as above). An unprotected deposed object's delete is not counted:
  OpenTofu deletes it, as the destroy would.

What a restore's lift leaves out is given by the apply that makes its boxes again. What a remove's
lift leaves out (a resource the state lacks, a box whose install failed; a resource unprotected) is the destroy's: one absent is nothing to destroy. A `boxes` output a lift
planned again or doing more than the protection cannot read (unknown, or left out by `-target`)
is no refusal; one it reads is checked as rule 4 says.

## 7. Restore keeps addresses

A restore is, per unit, one `apply -replace=<address>` for each address in each box's `remake`,
with `secrets_export` and `restore_pending = true`. The reserved addresses and their DNS records
are never replaced or destroyed: their destroy is never planned. Only `remove` destroys a unit
whole.

The root uses neither `prevent_destroy` (it would block `remove`) nor `lifecycle { destroy =
false }` (it would make `tofu destroy` forget the resource).

A create from a set (`create --from-set`) makes each unit of the set the same way, by its first
apply rather than a `-replace`: with `secrets_export` and `restore_pending = true`, its boxes made
from their exports, the handoffs to them never run (rule 8).

A restore ends with an ordinary apply of the unit with `restore_pending = false`, once every box's
backup is restored: it settles what the restore's apply set aside (the kit's version), so the next
power plan is clean.

## 8. Restore replays no step

Every first-install value that came from a handoff or from the operator (a kit and its code, an
enroll token, a VPN join key, an analysis key) may instead come from the box's secrets export.
With `secrets_export` given, the root requires none of them. With both, it refuses: the export is
the box itself.

## 9. Handoffs can be issued again

Issuing a kit again, before the first one is taken, is accepted by the issuing product. The target
takes the latest kit. An interrupted create then resumes by issuing again.

## 10. Names

- Every unit of a deployment gets the same `slug`.
- The `names` of different units' boxes never overlap.
- One unit of a deployment names its cloud resources by the bare slug: the first unit in the
  stack's order that `create` makes (neither optional nor repeated). Every other unit adds a
  suffix: its unit name, or `unit_name` for a repeated unit.
- Disk and image keys follow the resource names, so a cloud's cleanup of one unit never matches
  another unit's.

## A product on several clouds

A unit runs on one cloud, and a deployment may hold units of one product, or of several, on
different ones ([the operator's example](guide.md#one-deployment-on-two-clouds)). For a product to be
one of them:

- **A root per cloud**, each named under the descriptor's `roots`, with that cloud's location variable
  under `location_var` ([descriptor](descriptor.md)). A unit on a cloud without one is refused before
  anything is made: `product <product> has no root <cloud> (roots: …)`.
- **The same outputs from every root**: the same boxes, and each output another product is wired from
  under one name. A stack's wiring and a handoff name them whatever the cloud.
- **The same product variables where another unit gives them**: a wired variable, a handoff's
  `kit_var` and `code_var` are declared by every root. A root without one is refused (`<variable> is
  given to the unit, and its root declares no such variable`). None bears the name of an account
  variable of a cloud it runs on (rule 3: `network`, `gateway`, `dns`, `project`, `bucket`, …).
- **What one cloud alone needs** is a create option, asked only where the root declares its variable (a
  box's static address on premise). An `env` key is the product's on every cloud: one that a single
  cloud's root reads is `optional: true`, and that root refuses it missing.
- **A wired value may come from another cloud.** An output meant for another product is a name or an
  address reachable from outside the producer's network, never a private address or a cloud's own
  identifier (a security group). A producer whose firewall admits its consumers takes their sources
  from the operator: a consumer's `address` is not what the producer sees through a site's NAT.
- **A wired variable has a default, null.** A remove goes on when the producer's state is lost, and
  leaves the variable out: a root that requires it stops there (`No value for required variable`), and
  the operator gives the value by hand ([A state not in the
  store](operations.md#a-state-not-in-the-store)). To require it all the same, except while a remove
  lifts the protection and destroys:

```hcl
variable "endpoint" {
  type    = string
  default = null
  validation {
    condition     = var.endpoint != null || !var.deletion_protection
    error_message = "endpoint is wired from the hub: give it."
  }
}
```

A variable a stack holds back until `reconfigure` ([`later`](stack.md#later)) accepts null always.

## What stowage-deploy checks

On the JSON of every plan (`tofu show -json <planfile>`), before applying:

- rule 3: every variable it gives is declared with a compatible type. The variables are read by
  parsing `*.tf`, `*.tofu` and `*.tf.json` with an HCL parser;
- rule 4: `boxes` is present and complete, and every `stowage_vm_install` in the plan is in some
  box's `remake`;
- rule 4: `boxes`' names are known at plan; a made box's `server` is in its `remake`; a
  `stowage_vm_install` the plan deletes is exempt from the remake check;
- rule 5: a power plan only updates `server` addresses in place (no replace), and each box's
  `stowage_vm_install` in place in its `power` and `private_key_file` alone, to the plan's
  `power` and `ssh_key_file` (or the key to null, the root having the variable), nothing in it unknown; a `stowage_vm_seed` updated in place in its
  `ctl_path` alone, nothing in it unknown, and a `terraform_data` a box's `remake` names in its
  `input` alone, to the plan's `disk_dir` (its `output` unknown), are taken too (paths of the planning machine);
- rule 7: a restore plan destroys or forgets nothing outside `remake`;
- a remove's destroy plan destroys no `terraform_data` or `null_resource` the root no longer
  declares (its module and its resource, the instance keys left out): a destroy-time step it may
  hold, a `when = destroy` provisioner such as a VM's stop before its disks are deleted, went with
  the configuration and would not run. The state records no provisioner, so such an object
  without a step is refused too. A remove plans every unit's destroy (unrefreshed) and checks it
  before it lifts or destroys any unit (a plan that fails otherwise is warned and left to that
  unit's own destroy, which checks it then, after the units before it). Refused, nothing more applied or recorded, naming each address and the way out: the
  root applied first while the boxes run (`stowage-deploy tf <slug> <unit> [<name>] apply`, which
  drops them as the root now says), or, with the boxes' machines gone from their host,
  `tf <slug> <unit> [<name>] state rm '<address>'…`; then the remove again. A restore's plan
  destroys nothing outside `remake` (rule 7), such an object included. An ordinary apply drops
  them unchecked, so a product release that drops a destroy-time step destroys or replaces
  nothing else in the same apply (the product author's to keep). The check reads the
  configuration's `resource` blocks alone: a `removed` block that keeps the step is read as
  undeclared too (`tf … apply` runs it), and a provider resource's own `when = destroy`
  provisioner is not checked (a root keeps such a step on a `terraform_data`);
- rule 10: no two units' `names` overlap, and no two units' resources share a name.
