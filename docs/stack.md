# The stack: `stacks/<name>.yaml`, in the operator's directory

A stack says which units make a deployment and how they are wired. The word is used as Terragrunt
uses it: a stack is a set of units, and a unit is one root with its own state. A **deployment** is
one slug, one instance of a stack.

Strict: an unknown key is refused.

```yaml
format: 1
stack: <name>
units:
  <unit>:
    product: <name>              # a product descriptor's `product`
    root: <unit in the product>  # optional: when the product's descriptor has several roots per cloud
    optional: false              # true: made by create --with <unit>, or later by add
    repeated: false              # true: never made by create; each instance added by add <slug> <unit> <name>
    after: [<unit>]              # optional: an order no wiring implies
    stack_ipv6: true             # optional, true or false: the root variable stack_ipv6 (below)
wiring:                          # a consumer's variable from a producer's output, given before the consumer's plan
  <unit>:
    <variable>: { from: <unit>, output: <boxes.<box>.<field> | <output name>>, secret: false }
later:                           # values given once the deployment runs (reconfigure); the unit is applied without them until then
  <unit>:
    <variable>: { option: <create option>, with: [<variable>] }
```

## Rules

- A unit is not both `optional` and `repeated`.
- Nothing is wired from a repeated unit.
- A contract variable (contract rule 3) is never wired, and a `later` variable is not also wired.
- At least one unit is made by `create`.
- Unit names follow the slug's grammar (no dot).
- A `later` variable is its option's variable. A secret `later` option has an `operator_file`:
  its value is kept there, sealed with the operator's files, and read on every run. The deployment
  record keeps only which `later` variables were given (`given`), never a value.
- A wired variable may be held back in a `later`'s `with`; a `later` variable itself is never wired.

## `stack_ipv6`

A unit's `stack_ipv6` (`true` or `false`) is given to its root as the variable `stack_ipv6`
(contract rule 3); left out (or `null`), the variable is not given and the root's default holds. A
root built on `terraform-stowage-vm` 0.7.0 or later passes it to its boxes' `stack_ipv6`: IPv6 on
a box's stack apart from its link (Stowage 0.67.0's `vm seed --stack-ipv6`, the box's release
built by Stowage 0.67.0 or later). `true` with the link's IPv6 off is a box reached over an
overlay (a mesh VPN), whose front serves the overlay's clients by their own IPv6 address; on
Scaleway, whose module reserves an IPv6 prefix by default, the root gives such a box `ipv6 =
false` beside it (how a root reads the variable is its product's to document).

A box reads it once, when it is made, and the VM module refuses another value at every later
plan. So the value is fixed with the unit:

- **Recorded before the unit is first planned**, in the deployment record (`settings.stack_ipv6`:
  `true`, `false`, or `null` when the stack leaves it out): by `create` and `add` before the record
  is first written, and by any other run's apply of a unit that records none and was never
  applied, before that apply (`tf` records nothing). A unit applied with none recorded (made
  before stowage-deploy recorded it) was made with it left out. Every later run gives the recorded
  value (`null`: the variable is not given): an upgrade, a power change, `reconfigure`,
  `credentials`, `adopt`, a `restore` (whose boxes are made again with it), a create taken up,
  `tf`.
- **A carried unit** (its boxes made by another tool) is given the stack's value by `adopt`, which
  records it only once that unit's apply went through. The stack must say what its boxes were
  made with: the VM module refuses another value at the adopt's plan (`<slug>/<unit>: its plan
  failed`, its message in the run's log), nothing is recorded, and the key fixed, `adopt` is run
  again.
- **The stack saying otherwise refuses the run before it plans, backs up or changes anything**,
  every instance of the deployment checked first (`create` taken up, `add`, `reconfigure`,
  `credentials`, `upgrade`, `stop`, `start`, `adopt`, `restore`; `tf` checks its unit): the key
  changed, taken away, or given to a unit made without it.
  `<slug>/<unit>[.<name>]: units.<unit>.stack_ipv6 in stacks/<stack>.yaml is <value|left out>, and
  the unit's boxes were made with it <value|left out>: a box reads it once, when it is made; <set
  it back to <value>|take it out of the stack>, or make the boxes again with it: <commands>`, the
  commands joined by `, then `, as `remove` and `add` take them:
  - a repeated unit's instance: `stowage-deploy remove <slug> <unit> <name>`, then
    `stowage-deploy add <slug> <unit> <name> [options]`;
  - an optional unit: first `stowage-deploy remove` of each unit of the deployment that needs it
    (wiring or `after`, at any depth; each instance of a repeated one, `remove <slug> <unit>
    <name>`), in the order `remove` takes them (the reverse of the stack's), then the unit's own,
    then `stowage-deploy add … [options]` of the unit and of each of those, in the stack's order;
  - otherwise, or when a unit made by `create` needs it: `stowage-deploy remove <slug>`, then
    `stowage-deploy create <slug> --stack <stack> [options]`.
- **`remove`** gives each unit the recorded value whatever the stack says, and none when nothing
  is recorded or its root declares no `stack_ipv6`; it records and checks nothing: a unit is
  removed after the key changed or its root dropped the variable.
- The stack giving it for a unit whose root (on the deployment's cloud) declares no `stack_ipv6`
  is refused before it is recorded: `<slug>/<unit>: stacks/<stack>.yaml gives
  units.<unit>.stack_ipv6, and the root of <product> on <cloud> declares no stack_ipv6 (<why>):
  take the key out of the stack, or <fix>`. Every run but a remove refuses a unit recorded with a
  value whose root declares none (a new pin's: `upgrade` refuses it before it asks a box, backs up
  or applies anything; a set's at a restore; a development run's local package): `<slug>/<unit>:
  its boxes were made with stack_ipv6 <value> (units.<unit>.stack_ipv6 of stacks/<stack>.yaml),
  and the root of <product> on <cloud> declares no stack_ipv6 (<why>): <fix>`. `<why>` and `<fix>`
  are `its release cannot take it` and `pin a release whose root declares it`; for a unit run from
  a local package (`--root-dir`), `its local package cannot take it` and `declare a stack_ipv6
  variable (bool) in the root of its local package (--root-dir <dir>)`.
- A repeated unit's instances take the unit's value, each recorded when it is first planned.

## Order

The order is derived from `wiring` and `after`, with Terragrunt's semantics:

- a consumer is never planned before its producer is applied;
- destroys go in the reverse order;
- a cycle is refused.

## `later`

A `later` variable, and every variable in its `with`, is left out (null) until the operator gives
it by `reconfigure`. The root must accept them all null.

## Example: two products, one wired to the other

```yaml
format: 1
stack: pair
units:
  hub: { product: alpha }
  app: { product: beta, optional: true }
wiring:
  app:
    endpoint: { from: hub, output: endpoint }
later:
  app:
    analyzer_key: { option: analyzer-key, with: [endpoint] }
```

## Example: a base and a repeated unit

```yaml
format: 1
stack: staged
units:
  base:  { product: gamma }
  relay: { product: alpha, repeated: true, after: [base] }
```
