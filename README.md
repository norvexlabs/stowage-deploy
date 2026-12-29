# stowage-deploy

Deploys and runs stacks of [Stowage](https://github.com/norvexlabs/stowage) releases on clouds,
from an operator's machine. Each unit of a stack is one of a product's OpenTofu root modules,
taken from the product's signed release in the registry and pinned by digest. stowage-deploy
creates, checks, powers, reconfigures, upgrades, backs up, restores and removes them. It knows no
product: a product says what it needs in its `stowage-deploy.yaml`, and an operator says which
units make a deployment in a stack.

**Status:** pre-1.0. Tested offline (real OpenTofu against fake boxes and fake signed releases),
and run live on TrueNAS SCALE: the whole cycle below (states on the operator's machine), and
deployments made fresh and made again from an imported backup set; not yet run on Scaleway or
vSphere, nor one deployment on two real clouds. What comes next: [TODO.md](TODO.md).

## The stack, end to end

<p align="center"><a href="https://github.com/norvexlabs/stowage"><img src="docs/img/stack-1.svg" alt="1. Stowage, package and run: builds a product once, signs it and publishes it; its installer runs it on Docker, Kubernetes or a VM, and keeps caring for it" width="180"></a><a href="https://github.com/norvexlabs/terraform-provider-stowage"><img src="docs/img/stack-2.svg" alt="2. OpenTofu provider, declare it: makes an install part of your infrastructure code, beside the machine or cluster it runs on" width="180"></a><a href="https://github.com/norvexlabs/terraform-stowage-vm"><img src="docs/img/stack-3.svg" alt="3. VM module, one machine: turns a product into one ready VM on a cloud, written once for every product and every cloud" width="180"></a><a href="https://github.com/norvexlabs/stowage-deploy"><img src="docs/img/stack-4.svg" alt="4. stowage-deploy, whole stacks (you are here): deploys several products together from one command, then backs them up, upgrades and restores them" width="148"></a><br><sub>Each box links to its project. Use only what you need: each project works alone, on top of the ones before it.</sub></p>

**stowage-deploy is the top layer: whole stacks.** From an operator's machine it applies each
unit's OpenTofu root in order, giving one root's outputs to the next, and keeps the states,
records and backups in its store. It runs what OpenTofu does not: checks, backups, restores and
handoff kits, each one a `<short>-stow` verb over SSH. It takes each product's roots from its
signed release (`stowage fetch`), reads the boxes the roots make through their `boxes` output
(the [root contract](docs/contract.md)), and decides nothing about a release itself.

## In two minutes

<p align="center">
  <img src="docs/img/demo.gif" alt="stowage-deploy on a TrueNAS SCALE VM: release notes 1.0.0, create (its plan shown and confirmed), check, backup, release 1.0.1 and upgrade, show, check (the box at 1.0.1), remove (the slug typed back), list" width="820">
  <br><sub>One cycle of a fictional product, notes, on a throwaway TrueNAS SCALE VM: a release
  pinned, the deployment made from its plan, checked, backed up, upgraded to the next release
  (a backup set first), removed. Real runs; the waits are cut. Recorded with
  <a href="docs/demo/">docs/demo</a>.</sub>
</p>

## What it needs

On the operator's machine:

- [OpenTofu](https://opentofu.org) 1.13 or later (`tofu` on the path);
- Stowage's `stowage` 0.62.0 or later, for `stowage resolve` and `stowage fetch`: one whose
  `stowage capabilities` names `release-discovery`, refused otherwise, naming the release to
  install (`STOWAGE` in `.env` names another binary);
- `ssh` (OpenSSH), and `gpg` and `gpgv` (GnuPG) for the OpenTofu providers a root needs from GitHub
  ([The provider mirror](docs/operations.md#the-provider-mirror));
- a cloud, or several: a Scaleway account, a TrueNAS SCALE host, a vCenter ([Clouds](docs/operations.md#clouds));
- an S3-compatible store for the states, records and backups, whatever the cloud
  ([Store](docs/operations.md#store)); or `STATE_STORE=local` to keep them on this machine;
- from the product's vendor: the registry prefix, a pull account, the release public key (or its release
  workflow's identity).

## Install

Each release on GitHub carries `stowage-deploy_<version>_<os>_<arch>.tar.gz` for linux and darwin,
amd64 and arm64, `stowage-deploy_<version>_SHA256SUMS` and its Sigstore bundle
`stowage-deploy_<version>_SHA256SUMS.sigstore.json`: the checksums signed keyless by this
repository's release workflow from the release's tag (ECDSA P-384, SHA-384), checked with cosign v3:

```sh
v=0.1.0 os=linux arch=amd64
cosign verify-blob stowage-deploy_${v}_SHA256SUMS --bundle stowage-deploy_${v}_SHA256SUMS.sigstore.json \
  --certificate-identity https://github.com/norvexlabs/stowage-deploy/.github/workflows/release.yml@refs/tags/v${v} \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
sha256sum --check --ignore-missing stowage-deploy_${v}_SHA256SUMS
tar -xzf stowage-deploy_${v}_${os}_${arch}.tar.gz stowage-deploy && install -m 0755 stowage-deploy ~/.local/bin/
stowage-deploy version
```

From 0.11.0 on, each archive also has a build provenance attestation, checked with
`gh attestation verify` ([SECURITY.md](SECURITY.md)).

From a checkout: `make build` (Docker alone) writes `./bin/stowage-deploy`.

## Quick start

An operator's directory holds `.env` (every key: [The operator's
directory](docs/operations.md#the-operators-directory)), `stacks/` and `pins/`; stowage-deploy finds
it from the working directory up (or `STOWAGE_DEPLOY_HOME`).

```sh
stowage-deploy init alpha --from registry.example/acme/alpha-installer --key release.pub --cloud truenas
                                             # keys/, pins/alpha.env, .env with every key explained, the product's stacks
$EDITOR .env                                 # fill the empty keys
stowage-deploy doctor                        # each check, each failure with its fix
stowage-deploy create acme --stack pair      # doctor first, then the stack's units, in order, handoffs between them
stowage-deploy check acme
stowage-deploy backup acme
```

One component on premise and another at a cloud, in one deployment, shown whole: [One deployment on
two clouds](docs/guide.md#one-deployment-on-two-clouds).

## Commands

Each command is described in [operations.md](docs/operations.md#commands).

| Command | What it does |
|---|---|
| `init`, `doctor` | a new operator's directory for a product (its release keys, its first pin, `.env` with every key explained, the product's stacks); every check before anything is made, each failure with its fix (`create` runs it first) |
| `create`, `add`, `remove` | a deployment, an optional unit or an instance of a repeated one (its options, its release inputs: `--input`); removed in reverse order |
| `reconfigure`, `credentials` | later values and changed options; the `.env` credentials given again |
| `rekey` | every state written again with a new `STATE_PASSPHRASE` (the old one as `STATE_PASSPHRASE_OLD`) |
| `releases`, `changelog` | what is newer than a product's pin on its channel, signed, a yanked one marked; the changelog from the pin to the latest (or `--to` a version), or of one version |
| `pin`, `upgrade` | choose, then apply (`pin` prints the changelog from the current pin first): `pin` fetches a product's release, checks its signature and pins it by digest, the one pin every deployment of the product is made and upgraded at (no deployment touched); `upgrade` moves a deployment's units to it, a backup set first ([Updating a deployment](docs/operations.md#updating-a-deployment)) |
| `stop`, `start` | power, per unit |
| `check` | per box: `status --json`, the descriptor's check, closed ports, kits |
| `backup`, `backup import`, `restore` | one set of every box's backup; a set made from backups taken elsewhere; a deployment restored from a set, addresses kept (`create --from-set`: one made from a set) |
| `adopt` | a deployment another tool made, taken up at its products' pins |
| `list`, `show`, `logs`, `templates` | deployments, a deployment's boxes, the runs' logs, the products' templates |
| `tf` | OpenTofu itself on a unit's state |
| `ssh` | a shell on a deployment's box, or one command there, trusting its pinned host key alone |
| `recipients` | the backup identity and the operator's files sealed again once `AGE_RECIPIENTS` changed: a key removed makes a new backup identity, the one before kept for older sets ([Changing AGE_RECIPIENTS](docs/operations.md#changing-age_recipients)) |
| `unlock` | a deployment's lock (or the operator's: `unlock operator`), left by a run gone, taken away |
| `bootstrap` | this machine an operator's again, from the sealed operator files (`.env` included), given the store's keys in the environment and the age identity, no cloud's ([Bootstrap](docs/operations.md#bootstrap)) |
| `version` | this stowage-deploy's version |

## Documentation

| Document | What it holds |
|---|---|
| [docs/guide.md](docs/guide.md) | the operator's guide: first steps, one deployment on two clouds, daily backups, disaster recovery, upgrades, disconnected sites |
| [docs/operations.md](docs/operations.md) | the commands, handoffs, the provider mirror, the store, the clouds, the operator's directory, releases and pins |
| [docs/contract.md](docs/contract.md) | what a product's root module must do to be run as a unit, on one cloud or several |
| [docs/descriptor.md](docs/descriptor.md) | a product's `stowage-deploy.yaml` |
| [docs/stack.md](docs/stack.md) | an operator's stack: units, each one's cloud and location, wiring, order, a unit's stack IPv6 |
| [docs/DESIGN.md](docs/DESIGN.md) | for contributors: the layers, the decisions and why |
| [CHANGELOG.md](CHANGELOG.md) | the releases |

## Repository

| Path | What |
|---|---|
| `cmd/stowage-deploy` | the command line |
| `internal/app` | the operations |
| `internal/model` | the descriptor, the stack, pins, records (strict decoding) |
| `internal/unit`, `internal/tofu`, `internal/plan`, `internal/rootmod` | one unit's OpenTofu runs, the plan checks, a root's variables |
| `internal/stowagecli`, `internal/roots`, `internal/mirror` | releases through `stowage`, the package cache, the provider mirror |
| `internal/remote`, `internal/backup`, `internal/operator`, `internal/store`, `internal/backend`, `internal/provider` | SSH, backup sets, the sealed operator files, the objects' store, the store as `.env` names it and OpenTofu's backend, the clouds |
| `internal/ui` | the terminal: every output, table, wait and question, styled or plain ([Plain and styled output](docs/operations.md#plain-and-styled-output)) |
| `testdata/` | fictional products, roots and stacks; Stowage's machine objects (`testdata/machine`) |
| `test/` | the hooks' test, `stack-sync.sh` |
| `docs/demo/` | how `docs/img/demo.gif` is recorded: a real cycle on a throwaway TrueNAS VM (`record.sh`, the tape, the fictional product's OpenTofu root and descriptor) |

## Building and testing

Docker is the only requirement:

```sh
make check        # gofmt, go vet, staticcheck, govulncheck, the hooks' test, go test -race with the pinned OpenTofu
make build        # ./bin/stowage-deploy, only after green checks
make release-check  # the GoReleaser configuration and a snapshot release, unsigned; each binary audited (symbol table kept, govulncheck -mode binary)
make stack-sync   # testdata/machine against a Stowage checkout (STOWAGE_DIR)
```

`make test` is the fast loop. The flow tests run real OpenTofu against a fake `<short>-stow` and
fake signed releases; under `make check` a flow test without `tofu` fails rather than skips.

License: Apache-2.0 ([LICENSE](LICENSE)).
