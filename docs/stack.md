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
    cloud: <cloud>               # optional: the cloud the unit is made on (below)
    location: <location>         # optional: where on that cloud (below)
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

## `cloud` and `location`

Where a unit is made: `cloud` is a cloud's name as `.env`'s `PROVIDER` gives it
([Clouds](operations.md#clouds)), `location` a place on it (a zone, a pool, a datastore).

A new unit is made (by `create`, `add` or `create --from-set`: a backup set holds no place):

- **on the stack's `cloud`**, else `PROVIDER`'s;
- **in the stack's `location`**, else, on `PROVIDER`'s cloud, in `--location`, else in the one location
  the deployment's units on that cloud are in, else in the cloud's default location.

- Units of the deployment in several locations of that cloud, and none said: refused,
  `<slug>/<unit>: the deployment has units in several locations of <cloud> (<locations>): say which
  one with [--location, or ]units.<unit>.location in stacks/<stack>.yaml`.
- `--location` is for a unit the stack gives no location, on `PROVIDER`'s cloud: one no such unit takes
  is refused (`--location <location>: no unit made by this run takes it: …`), and so is, when no unit
  made now takes it, another than the one a unit of the run was made in.
- A unit a stopped `create` or `add` began takes the location the stack, or `--location`, gives when the
  same command is run again, while nothing of it is made: a wrong location is corrected there, for every unit begun and
  not made. Once its
  state holds a resource it is refused (`<slug>/<unit>: units.<unit> in stacks/<stack>.yaml says location
  <location>, and a run that stopped began the unit on <cloud> in <location>: …`): its location set back,
  the same command takes it up, or it is [made again](#to-make-a-unit-again) at the new location. Its `cloud` stays, as below.
- On a repeated unit the two keys are every instance's: an instance has none of its own in the stack.
- A `cloud` that is not a lower-case name (letters, digits, dashes), or a `location` that begins or
  ends with a space or holds a control character, is refused when the stack is read:
  `stacks/<stack>.yaml: units.<unit>.cloud: …`.
- Before anything is made or recorded, every cloud, location, root and key the run will use, the
  products' own `.env` keys among them, is checked. Refused, naming the units: a cloud there is not
  (`<slug>/<unit>: cloud <cloud>: no such provider (…)`), `.env` keys missing (`<slug>/<unit>: .env
  lacks <KEY>… (cloud <cloud>)`, one line for each cloud), a location the cloud does not serve and a
  product with no root there (`<slug>/<unit>, on <cloud>: …`).

**A unit stays where it is made.** The deployment's record holds each unit's cloud and location, and
every later run takes them from there, whatever `PROVIDER` is by then. `remove`, `backup`, `check`,
`ssh`, `show` and `rekey` do not read the stack's. A stack that says neither conflicts with nothing;
one that says another place refuses the run before it plans, backs up or changes anything, every
instance checked first, in the commands that check [`stack_ipv6`](#stack_ipv6):

`<slug>/<unit>: units.<unit> in stacks/<stack>.yaml says cloud <cloud>, location <location>, and the
unit is on <cloud> in <location>: a unit stays where it is made; set its cloud back to <cloud> and its
location back to <location> or take the key out of the stack (to make it again there:
docs/stack.md, To make a unit again)`

To move a unit is [to make it again](#to-make-a-unit-again), there.

**Between clouds**, a wired value and a handoff's kit go as they do within one: read from the
producer's state, and carried by the operator's machine over SSH. The boxes must reach the address
wired: nothing links the clouds' networks ([the guide's
example](guide.md#one-deployment-on-two-clouds)).

## To make a unit again

A unit's place and its `stack_ipv6` are fixed when it is made. To change one, the unit is removed and
made again: **its boxes and their data are destroyed**, and the new one is empty, at a new address.

1. **What the boxes hold.** To keep it, the whole deployment goes through a [backup
   set](operations.md#a-deployment-made-from-a-set), which holds no place: `backup <slug>`, the commands
   of the last line of step 4, with `create <slug> --stack <stack> --from-set <time>`.
2. **The stack**, before the remove: the unit's new `cloud`, `location` or `stack_ipv6`; and, for every
   unit step 4 removes, its `cloud` and `location` as `show <slug>` gives them, where the stack gives none:
   without them it is made again on `PROVIDER`'s cloud, in the location a new unit takes.
3. **That it can be made there**, before the remove, as the add or the create checks it only after: `doctor`
   passes with no `!` line about the new cloud; the cloud serves the location; the product's release now
   pinned has a root on that cloud (its descriptor's `roots`), and `.env` its keys.
4. **The commands**, each with its options again:
   - an instance of a repeated unit: `remove <slug> <unit> <name>`, then `add <slug> <unit> <name>`;
   - an optional unit: `remove <slug> <unit>`, then `add <slug> <unit>`. The units that need it (wiring or
     `after`) go first, the last of the stack's order first (`remove` refuses it before them, naming
     them), and are added again after it, in the stack's order;
   - any other unit, or one that a unit made by `create` needs: `remove <slug>`, then `create <slug>
     --stack <stack>`.

A `create` from a set, or a `restore`, under way is finished first: no unit is removed alone before. A
carried unit is adopted first; its record says where it is.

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
  it back to <value>|take it out of the stack> (to make the boxes again with it: docs/stack.md, To
  make a unit again)`.
- **`remove`** gives each unit the recorded value whatever the stack says, and none when nothing
  is recorded or its root declares no `stack_ipv6`; it records and checks nothing: a unit is
  removed after the key changed or its root dropped the variable.
- The stack giving it for a unit whose root (on the unit's cloud) declares no `stack_ipv6`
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

On two clouds: [the guide's example](guide.md#one-deployment-on-two-clouds).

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
