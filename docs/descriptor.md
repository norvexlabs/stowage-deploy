# The product descriptor: `stowage-deploy.yaml`

One file per product, at the top of its OpenTofu package (the product's `opentofu.dir` in its
`stowage.yaml`, which Stowage's `ship` publishes with each release): stowage-deploy reads it in the
package a unit runs, by its pin ([operations](operations.md#releases-and-pins)). It is data only. What a
release already says is never written here, but read from the release's `describe --json`
(Stowage's machine interface): its inputs, its secrets, its handoffs' questions and the keys they
give, its routes.

Strict: an unknown key is refused.

```yaml
format: 1
product: <name>                  # the product's name; a stack refers to it
location_var: <variable>         # the root's cloud-location variable (Scaleway: a zone), for every cloud;
                                 # or one per cloud: { <cloud>: <variable> }, each cloud roots names given one
roots:                           # the root module per cloud: a directory directly under the package, not modules
  <cloud>: <dir>
installers:                      # box → installer image name under the registry prefix
  <box>: <name>-installer

env:                             # .env key → root variable
  <KEY>:
    var: <variable>
    secret: false                # true: TF_VAR_*, redacted, never -var
    file: base64                 # optional: the key names a file; its content is given, base64
    optional: false              # true: the key may be empty or absent
    operator_file: false         # true: the file is sealed with the operator's files (bootstrap brings it back)
    with: [<KEY>]                # optional: given together, or not at all

create_options:                  # create's options (and reconfigure's) → root variables
  <option>:
    var: <variable>
    secret: false
    ask: false                   # asked on a terminal when not given, of a unit that takes the option
                                 # (its root on the cloud declares var, or a handoff answers with it)
    file_ok: false               # @FILE and - are accepted
    prefix: <text>               # optional: the value must start with it
    one_of: [<value>]            # optional
    list: false                  # comma-separated → list; added to a template's
    operator_file: <path>        # optional: kept there, sealed with the operator's files ({slug} expands)
    unit: <unit>                 # optional: the unit it applies to, when the product has several roots

templates:                       # presets of create options
  <name>:
    description: <text>
    <option>: <value>

sealed:                          # files a root writes sealed (sops) beside itself
  - file: "{slug}.<name>"
    var: <variable>              # the root's variable naming it
    resource: <address>          # replaced by `credentials` when the file must be written again

checks:                          # per box: a command run on the box over SSH (sudo)
  <box>: <command>               # prints KEY=VALUE lines; every key ending in _ok must be "yes"

identity:                        # per box: what makes the box itself
  <box>: <command>               # prints KEY=VALUE lines; recorded at backup, compared after restore

closed_ports:                    # per box: ports its public address must not answer, probed from the operator's machine
  <box>: [<port>]

handoffs:                        # per handoff of an issuing release (describe --json's `handoffs`)
  <handoff>:
    from: <box>
    to: <box>
    mode: install                # install: at the target's first install, by its unit's next apply
                                 # take: the target already runs; vm kit take with its ctl_path
    kit_var: <variable>          # install only: map, instance → kit file path (0600, removed after the apply);
                                 # "" once taken: the root keeps that box made without a kit
    code_var: <variable>         # install only: ephemeral map, instance → code (TF_VAR_*)
    instance: <text>             # optional: the instance name the handoff asks for
    answers:                     # each question describe --json lists for it
      <KEY>: { output: <boxes.<box>.<field>> } | { option: <option> } | { value: <text> }
```

## Rules

- A `sealed.file` contains `{slug}`.
- An `env` or `create_options` variable is never a contract variable (contract rule 3).
- A template holds no secret option.
- With one root on a cloud, the boxes in `boxes` are exactly the `installers`; with several, a
  subset.

- A `check` or `identity` command prints nothing secret: its output goes to the run's log.
- A secret answer to a handoff (`describe --json` says which) comes from an option or a sealed
  operator file, never from `value:`.
- `handoffs` names only handoffs the `from` box's release declares, and a `to` box whose product is
  the handoff's `for`.
- Units of one product whose roots are several (a repeated unit beside a base) list each root under
  `roots` as `<cloud>/<unit>`.
- A root is a directory directly under the package, never `modules` (the package's child
  modules): the layout Stowage packages.
