# stowage-deploy

Deploys and runs stacks of [Stowage](https://github.com/norvexlabs/stowage) releases on clouds,
from an operator's machine. Each unit of a stack is one of a product's OpenTofu root modules,
taken from the product's signed release in the registry and pinned by digest. stowage-deploy
creates, checks, powers, reconfigures, upgrades, backs up, restores and removes them. It knows no
product: a product says what it needs in its `stowage-deploy.yaml`, and an operator says which
units make a deployment in a stack.

**Status:** pre-1.0, built and tested offline (real OpenTofu against fake boxes and fake signed
releases); not yet proven on a cloud. What comes next: [TODO.md](TODO.md).

<!-- stack:begin: this block and docs/img/stack.svg are the same in the four projects' READMEs -->
## The stack, end to end

<p align="center">
  <img src="docs/img/stack.svg" alt="Four layers: Stowage ships a signed release to one OCI registry and its installer runs every operation on the target; the OpenTofu provider fetches that installer, checks its signature and runs it over SSH; terraform-stowage-vm makes one VM on one cloud with the provider's seed and install; stowage-deploy runs a stack of such OpenTofu roots and the operations outside OpenTofu through the same installer" width="960">
</p>

Four projects, one layer each. Every operation on a target is a run of the release's installer,
`<short>-stow`; the layers above it decide when and where, never how. Use only the layers you
need: an operator can run `<short>-stow` alone, and an OpenTofu root can use the provider alone.

| Layer | Project | Its job | What it hands on |
|---|---|---|---|
| 1. Package and operate | [Stowage](https://github.com/norvexlabs/stowage) | `stowage ship` builds a product's release, signs it and publishes it to one OCI registry. The release's installer, `<short>-stow`, installs it on a Docker host, a Kubernetes cluster or a Kairos VM, then runs every later operation there. Every rule about a release is Stowage's: the order of its versions, its signatures, its lifecycle. | the installer's [machine interface](https://github.com/norvexlabs/stowage/blob/main/docs/machine-interface.md): `describe`, `status`, `updates` and each verb's `--json`, the exit status, `vm seed --json`; `stowage resolve --json`; a product's OpenTofu roots, shipped in its release as a signed package that `stowage fetch` unpacks |
| 2. Declare | [terraform-provider-stowage](https://github.com/norvexlabs/terraform-provider-stowage) | Makes an install an OpenTofu resource beside the VM, cloud or cluster it runs on, inside a larger OpenTofu root. It fetches the installer, checks its signature, runs `<short>-stow` on the target (locally, or over SSH with the host key pinned) and reads its `--json`. | `stowage_vm_seed`, `stowage_docker_install`, `stowage_kubernetes_install`, `stowage_vm_install`, the kit resources, a data source per shape |
| 3. One box | [terraform-stowage-vm](https://github.com/norvexlabs/terraform-stowage-vm) | One release as one VM, a *box*, on one cloud (Scaleway, TrueNAS SCALE): the cloud's resources, the provider's seed and install, written once for every product. | the `box` output that stowage-deploy's root contract reads |
| 4. Stacks | [stowage-deploy](https://github.com/norvexlabs/stowage-deploy) | Runs a stack of products' OpenTofu roots from an operator's machine: in order, one root's outputs given to the next, state and credentials kept in its store. Runs what OpenTofu does not do (checks, backups, restores, handoff kits) over SSH, each a `<short>-stow` verb. | deployments an operator creates, upgrades, backs up, restores and removes |

| Stage | Layer | What happens |
|---|---|---|
| **Publish** | Stowage | `stowage lint`, then `stowage ship`: what changed is built, signed by digest and pushed; the channel moves. |
| **Pick a release** | Stowage | `stowage resolve` gives a version's installer by digest, its signature checked; `stowage fetch` unpacks its OpenTofu roots. |
| **Make the machine** | terraform-stowage-vm, or your own root | The cloud's provider makes the server from `stowage_vm_seed`'s disk and first-boot seed. |
| **Install** | provider | `stowage_*_install` fetches the installer by digest, checks it and runs `<short>-stow install`. |
| **Change, upgrade, roll back** | provider | An apply with new inputs or a new `version` re-runs the installer, or runs `upgrade` or `rollback`. |
| **A stack of products** | stowage-deploy | `create`, `upgrade`, `stop`, `start` and `remove` apply each unit's root in order. |
| **Day 2 outside OpenTofu** | stowage-deploy | `check`, `backup` and `restore` run `<short>-stow status`, `backup run --output -` and `restore --input -` over SSH. |
| **Remove** | provider, the cloud's provider | A Docker or Kubernetes install is uninstalled. A VM install is forgotten, and the VM is destroyed with its server. |

**One rule, one owner.** No layer re-implements a lower one: it calls it. When a layer needs
something a lower one decides, it reads it from that layer's interface: Stowage's machine
interface, the provider's resources, the module's `box`. If the interface lacks it, the lower
layer adds it first.
<!-- stack:end -->

## What it needs

On the operator's machine:

- [OpenTofu](https://opentofu.org) 1.13 or later (`tofu` on the path);
- Stowage's `stowage` 0.58.0 or later, for `stowage resolve` and `stowage fetch` (`STOWAGE` in
  `.env` names another binary);
- `ssh` (OpenSSH), and `gpgv` for the OpenTofu providers a root needs from GitHub
  ([The provider mirror](docs/operations.md#the-provider-mirror));
- a cloud account: Scaleway, or a TrueNAS SCALE host with an S3-compatible store
  ([Clouds](docs/operations.md#clouds)); or `STATE_STORE=local` to keep states on this machine;
- from the product's vendor: the registry prefix, a pull account, the release public key.

## Install

Each release on GitHub carries `stowage-deploy_<version>_<os>_<arch>.tar.gz` for linux and darwin,
amd64 and arm64, and `stowage-deploy_<version>_SHA256SUMS`, signed by the Norvex Labs release key
(`keys/norvexlabs-gpg-public.asc`, fingerprint `686D3351040F9F4463D9D3AC0C705E9BAA4F4981`):

```sh
v=0.1.0 os=linux arch=amd64
gpg --dearmor < norvexlabs-gpg-public.asc > norvexlabs.gpg
gpgv --keyring ./norvexlabs.gpg stowage-deploy_${v}_SHA256SUMS.sig stowage-deploy_${v}_SHA256SUMS
sha256sum --check --ignore-missing stowage-deploy_${v}_SHA256SUMS
tar -xzf stowage-deploy_${v}_${os}_${arch}.tar.gz stowage-deploy && install -m 0755 stowage-deploy ~/.local/bin/
stowage-deploy version
```

From a checkout: `make build` (Docker alone) writes `./bin/stowage-deploy`.

## Quick start

An operator's directory holds `.env` (every key: [The operator's
directory](docs/operations.md#the-operators-directory)), `stacks/` and `pins/`; stowage-deploy finds
it from the working directory up (or `STOWAGE_DEPLOY_HOME`).

```sh
stowage-deploy release alpha 1.0.0 --from registry.example/acme/alpha-installer   # pins/alpha.env
stowage-deploy create acme --stack pair      # the stack's units, in order, handoffs between them
stowage-deploy check acme
stowage-deploy backup acme
```

## Commands

Each command is described in [operations.md](docs/operations.md#commands).

| Command | What it does |
|---|---|
| `create`, `add`, `remove` | a deployment, an optional unit or an instance of a repeated one; removed in reverse order |
| `reconfigure`, `credentials` | later values and changed options; the `.env` credentials given again |
| `release`, `upgrade` | a product's release fetched, its signature checked, pinned by digest; units moved to their pins |
| `stop`, `start` | power, per unit |
| `check` | per box: `status --json`, the descriptor's check, closed ports, kits |
| `backup`, `restore` | one set of every box's backup; a deployment restored from a set, addresses kept |
| `adopt` | a deployment another tool made, taken up at its products' pins |
| `list`, `show`, `logs`, `templates` | deployments, a deployment's boxes, the runs' logs, the products' templates |
| `tf` | OpenTofu itself on a unit's state |
| `bootstrap` | this machine an operator's again, from the sealed operator files |
| `version` | this stowage-deploy's version |

## Documentation

| Document | What it holds |
|---|---|
| [docs/operations.md](docs/operations.md) | the commands, handoffs, the provider mirror, the store, the clouds, the operator's directory, releases and pins |
| [docs/contract.md](docs/contract.md) | what a product's root module must do to be run as a unit |
| [docs/descriptor.md](docs/descriptor.md) | a product's `stowage-deploy.yaml` |
| [docs/stack.md](docs/stack.md) | an operator's stack: units, wiring, order |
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
| `internal/remote`, `internal/backup`, `internal/operator`, `internal/store`, `internal/provider` | SSH, backup sets, the sealed operator files, the store, the clouds |
| `testdata/` | fictional products, roots and stacks; Stowage's machine objects (`testdata/machine`) |
| `test/` | the hooks' test, `stack-sync.sh` |

## Building and testing

Docker is the only requirement:

```sh
make check        # gofmt, go vet, staticcheck, govulncheck, the hooks' test, go test -race with the pinned OpenTofu
make build        # ./bin/stowage-deploy, only after green checks
make release-check  # the GoReleaser configuration and a snapshot release, unsigned
make stack-sync   # the stack block, docs/img/stack.svg and testdata/machine against a Stowage checkout (STOWAGE_DIR)
```

`make test` is the fast loop. The flow tests run real OpenTofu against a fake `<short>-stow` and
fake signed releases; under `make check` a flow test without `tofu` fails rather than skips.

License: Apache-2.0 ([LICENSE](LICENSE)).
