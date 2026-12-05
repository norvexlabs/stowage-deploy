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
