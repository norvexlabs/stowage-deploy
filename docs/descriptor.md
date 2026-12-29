# The product descriptor: `stowage-deploy.yaml`

One file per product, at the top of its OpenTofu package (the product's `opentofu.dir` in its
`stowage.yaml`, which Stowage's `ship` publishes with each release): stowage-deploy reads it in the
package a unit runs, by its pin ([operations](operations.md#releases-and-pins)). For a product that runs
on several clouds: [the contract's page](contract.md#a-product-on-several-clouds). It is data only. What a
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
workflow_identities: false       # true: the roots' provider (terraform-provider-stowage 0.22.0 or later) takes a
                                 # release workflow's identity as a key: release_public_key_files then holds
                                 # the operator's identities beside the public keys. Needs stowage-deploy 0.10.0
installers:                      # box → installer image name under the registry prefix
  <box>: <name>-installer

env:                             # .env key → root variable, asked for whatever the unit's cloud
  <KEY>:
    var: <variable>
    secret: false                # true: TF_VAR_*, redacted, never -var
    file: base64                 # optional: the key names a file; its content is given, base64
    optional: false              # true: the key may be empty or absent
    operator_file: false         # true: the file is sealed with the operator's files (bootstrap brings it back)
    with: [<KEY>]                # optional: given together, or not at all
    description: <text>          # optional, one line: the key's meaning, written above it in the .env init makes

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
    map: false                   # KEY=VALUE entries, comma-separated or repeated → an object (map(string));
                                 # merged over a template's key by key, the value given winning
    operator_file: <path>        # optional: kept there, sealed with the operator's files ({slug} expands)
    generate:                    # optional, a secret with an operator_file: made at the unit's first create
      length: <n>                # 12 to 128 letters and digits (A-Z, a-z, 0-9)
      min_upper: 0               # at least so many A-Z
      min_lower: 0               # at least so many a-z
      min_digits: 0              # at least so many 0-9
    from_export: <KEY>           # optional, a secret with an operator_file: taken from the unit's boxes'
                                 # secrets exports (their `secrets.<KEY>`) by a create from a set and a restore
    unit: <unit>                 # optional: the unit it applies to, when the product has several roots

templates:                       # presets of create options
  <name>:
    description: <text>
    <option>: <value>            # text; a list of text for a list option; a mapping for a map option
    inputs: { <KEY>: <value> }   # optional: release inputs (--input), under those given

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

stacks:                          # optional: the stacks the product offers, which init writes to stacks/<name>.yaml;
                                 # a unit's cloud and location are best left out, the operator's to add
  <name>:                        # a stack file's content (stack.md), its `stack` this name
    format: 1
    stack: <name>
    units: { <unit>: { product: <name> } }
```

## Rules

- Each of `stacks` is a stack as [stack.md](stack.md) checks it, its `stack` the name it is under;
  an `env` key's `description` is one line.
- No option is named `description`, `inputs` or `input`.
- An option is a list, a map, or neither. A map's keys and values are not empty and hold no `,` or
  `=`; a key given twice in one command is refused. `prefix` and `one_of` check each value of a
  list or a map. A secret is neither `one_of` nor a map.
- `generate` and `from_export` are a secret option's with an `operator_file`, not a list's;
  `generate` goes with neither `ask` nor `prefix`; its minimums together are at most its length.
  `from_export` names a key of the release's secrets (upper-case letters, digits and `_`).
- A template's `inputs` keys are input keys (a letter or `_`, then letters, digits or `_`; not
  `tls`), each value text. Every scalar of a template is taken as the text written (`18.10` stays
  `18.10`); a key written twice is refused; a merge key (`<<: *other`, or a list of them) takes
  another template's keys, its own winning, and with a list the first mapping holding a key giving
  it; an alias inside what it names, or a template past 10000 values once aliases are expanded, is
  refused.
- An `env` key does not begin with `SSH_SOURCES_` or `PUBLIC_ADDRESS_`: they are stowage-deploy's, one per cloud.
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

## Secret options

A secret option is given to its root as `TF_VAR_<var>` alone, never in a record or a `.tfvars.json`.

- **With an `operator_file`**, it is kept in that file (0600, under the operator's directory, sealed
  with the operator's files) and given to the root on every run after the one that set it — an
  upgrade, a power change, `credentials`, a restore —, read from the file: a root may declare the
  variable `ephemeral` with no default. The record notes the variables a unit was given so
  (`kept`): such a file not there (a machine `bootstrap` has not brought the files to) is refused,
  naming `bootstrap`; a file never written is an option never given, the variable left out.
- **The file holds one value for the deployment** (`{slug}` is its only placeholder), given to every
  unit that takes the option. A repeated unit's instances would share it: a repeated unit whose
  root takes such an option is refused by `create`, `add`, `reconfigure` and `upgrade` (`unit
  <unit> is repeated, and its root takes --<option>, a secret kept in one operator file …`).
- **Its value at the unit's first create** is, in this order: the one given (`--<option> VALUE`,
  `@FILE` or `-` with `file_ok`); the file a create taken up kept (a file already there for a new
  deployment is refused: give the option, or move the file away); `generate`'s, made on this
  machine (crypto/rand, each character drawn uniformly, the minimums placed, then shuffled;
  `--<option> generated, kept in <file>` is said); asked on a terminal (`ask: true`). It is never
  made again: `reconfigure <slug> --<option> …` replaces it.
- **`from_export: <KEY>`**: a create from a set (`create --from-set`) takes it, for a unit of the
  set, from the secrets exports of the unit's boxes in the set (`secrets.<KEY>`, as written, its
  trailing line breaks left out) and
  writes it to the file; a `restore` writes it there too, before the unit's boxes are made again
  from their exports, and seals the operator's files after. Refused, before anything changes: the
  option given beside it at a create from a set; a file already there holding another value (move
  it away); no export of the unit's boxes holding the key; two holding it with other values.
- **Without an `operator_file`**, it is given at the run that sets it alone (a first install's join
  key, say): the root keeps what it needs of it.
