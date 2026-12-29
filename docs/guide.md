# The operator's guide

How an operator runs a product's deployments with stowage-deploy, from the first start to a site
without internet. Each command is described in full in [operations.md](operations.md); this page
says in which order to use them.

## First steps

From the product's vendor: its installer repository (`<prefix>/<name>-installer`), the release
public key, and a pull account when the registry needs one. On this machine: OpenTofu, Stowage's
`stowage` 0.62.0 or later, OpenSSH ([What it needs](../README.md#what-it-needs)).

```sh
mkdir acme-ops && cd acme-ops                  # the operator's directory
stowage-deploy init alpha --from registry.example/acme/alpha-installer --key ../release.pub --cloud truenas
$EDITOR .env                                   # fill each empty key: its meaning is above it
stowage-deploy doctor                          # each check; fix what it names, run it again
stowage-deploy create acme --stack solo        # doctor first, then the stack's units
stowage-deploy check acme
```

`init` writes `.env` with every key the tool, the store, each cloud named and the product need, the product's stacks
under `stacks/`, its release key under `keys/` and its first pin under `pins/`. Make an age key
for `AGE_RECIPIENTS` before `doctor` (`age-keygen -pq -o ~/.config/sops/age/keys.txt`): the
operator's files and the backup identity are sealed for it. A second product joins the same
directory with `stowage-deploy pin <product> <version> --from …` and its keys added to `.env`
(`doctor` names any missing). Components at two places, one on premise and one at a cloud, make one
deployment: [One deployment on two clouds](#one-deployment-on-two-clouds).

## One deployment on two clouds

One component at the operator's site, on vSphere, and another at Scaleway, in one deployment: one
slug, one stack, one store, one backup set. Here `hub` (product `alpha`) runs at Scaleway and `app`
(product `beta`) on premise; `app` is given `hub`'s address and joins it with the kit `hub` issues.
Tested on two stand-ins for a cloud; not yet proven on two real clouds.

**What you arrange.** stowage-deploy joins no networks: it makes no VPN, tunnel, route or DNS record
between the two sites, and opens no firewall between them.

- *Which side connects.* The unit that is wired (`app`) opens the connection, to the address of the
  one it is wired from (`hub`). With `hub` at Scaleway the site only lets `app` out, and needs no
  VPN and no port opened inwards. The other way round, `hub` on premise, its address must be
  one Scaleway reaches: a private address is not, so the product gives a public name or address, and
  you forward its port at the site's edge.
- *The address wired* is reachable from the other site, and `hub`'s own firewall admits `app` as
  Scaleway sees it: from the site's public address, not from `app`'s. Which port, and how that
  source is given, is the product's to document.
- *This machine reaches both.* The handoff's kit is issued on `hub` over SSH from here, and given to
  `app` from here, never from box to box; every backup and check goes over SSH from here too. So this
  machine opens SSH to Scaleway's boxes and to the site's, and HTTPS to vCenter, its ESXi host,
  Scaleway's API, the store and the registry.
- *Each box reaches the registry* it takes its release from.

**The stack**, `stacks/two-sites.yaml`. Each unit names its cloud, so it does not depend on
`PROVIDER`; `app`, given no location, goes to `VSPHERE_DATASTORE`
([`cloud` and `location`](stack.md#cloud-and-location)):

```yaml
format: 1
stack: two-sites
units:
  hub: { product: alpha, cloud: scaleway, location: nl-ams-1 }
  app: { product: beta, cloud: vsphere }
wiring:
  app:
    endpoint: { from: hub, output: endpoint }   # beta's variable, from alpha's output
```

**The directory.** `init` with both clouds: the first is `PROVIDER`, and `.env` has a section for each.

```sh
mkdir acme-ops && cd acme-ops
stowage-deploy init alpha --from registry.example/acme/alpha-installer --key ../release.pub --cloud vsphere,scaleway
$EDITOR .env                       # below
$EDITOR stacks/two-sites.yaml      # above
stowage-deploy pin beta 2.1.0 --from registry.example/acme/beta-installer
```

**`.env`**, filled (`…` a secret; the keys left at their default, and those of the two products,
left out). This machine is 192.0.2.7 on the site's network, and Scaleway sees it at the site's public
address, 198.51.100.7: hence the two keys of `SSH_SOURCES` and of `PUBLIC_ADDRESS` (`init` leaves
`PUBLIC_ADDRESS` to fill for a cloud on premise: `lookup` would give its boxes the public one). The store is one bucket, here at
Scaleway, by its own keys ([Store](operations.md#store)). `AGE_RECIPIENTS`: [First
steps](#first-steps).

```sh
PROVIDER=vsphere
RELEASE_PUBLIC_KEY_FILES=keys/release.pub

# the tool
STATE_PASSPHRASE=…
SSH_SOURCES=192.0.2.0/24
PUBLIC_ADDRESS=192.0.2.7
AGE_RECIPIENTS=age1pq1…
REGISTRY_PULL_USER=acme
REGISTRY_PULL_PASSWORD=…

# the state store
STATE_S3_ENDPOINT=https://s3.nl-ams.scw.cloud
STATE_S3_REGION=nl-ams
STATE_BUCKET=acme-states
STATE_ACCESS_KEY=…
STATE_SECRET_KEY=…

# vsphere
VSPHERE_SERVER=vc.example.com
VSPHERE_USER=deploy@vsphere.local
VSPHERE_PASSWORD=…
VSPHERE_DATACENTER=dc1
VSPHERE_ESXI_HOST=esx1.example.com
VSPHERE_DATASTORE=ssd1
VSPHERE_NETWORK=servers
VSPHERE_GATEWAY=192.0.2.1
VSPHERE_DNS=192.0.2.53

# scaleway
SSH_SOURCES_SCALEWAY=198.51.100.7/32
PUBLIC_ADDRESS_SCALEWAY=198.51.100.7
SCW_ACCESS_KEY=…
SCW_SECRET_KEY=…
SCW_DEFAULT_PROJECT_ID=11111111-2222-3333-4444-555555555555
DISK_BUCKET=acme-disks
```

**Made:**

```sh
stowage-deploy doctor
stowage-deploy create acme --stack two-sites --address 192.0.2.20/24
stowage-deploy check acme
```

`doctor` checks both clouds, as the stack names Scaleway: what Scaleway lacks is a `!` line until a
deployment has a unit there, then a failure. `create` refuses it before it makes anything. `--address` stands for what `beta` asks for a box on premise: an option goes to the units
whose root takes it, here `app` alone. `create` makes `hub`, has it issue its kit, then makes `app`
with the address and the kit.

**Day to day**, a command asks for the keys of the clouds it changes something on
([the whole list](operations.md#clouds)):

| Command | Cloud keys it needs here |
|---|---|
| `backup acme`, `check acme`, `show acme`, `ssh acme app/<box>` | none |
| `upgrade acme` | those of the units that move: Scaleway's alone after a `pin alpha …` |
| `stop acme`, `start acme`, `reconfigure acme` | both |
| `tf acme app plan` | vSphere's |
| `remove acme` | both |

`remove acme` destroys `app`, then `hub`. To remove `app` alone, with vSphere's keys alone, the stack
makes it `optional: true`: `create … --with app` then makes it, `remove acme app` removes it.

To move a unit to the other cloud, see [`cloud` and `location`](stack.md#cloud-and-location): a unit
stays where it is made.

## Daily backups

`backup --all` takes one set per deployment: every box's backup, the operator's files sealed with
it. Run it from cron on the operator's machine, at a time the boxes are quiet:

```cron
# m h dom mon dow  command
30 2 * * *  cd /home/ops/acme-ops && stowage-deploy backup --all --yes >>backup.log 2>&1
```

A backup of a deployment another run holds is refused (`one run at a time`); the next night's
takes it up. Each set is named by its time, which the backup prints (the log keeps it);
`logs <slug>` shows the last run's errors.

## Disaster recovery

What to keep offline, apart from this machine: the age identity (`AGE_IDENTITY_FILE`), and the
store's keys. With these two, everything else comes back from the store.

- **This machine lost**: on a new one, in an empty directory, give the store's keys in the
  environment and run `stowage-deploy bootstrap` ([Bootstrap](operations.md#bootstrap)): `.env`,
  `stacks/`, `pins/` and every sealed file come back. Then `stowage-deploy doctor`.
- **A deployment broken**: `stowage-deploy restore <slug>` takes its last set (`--set <time>` an
  earlier one): everything is checked before anything changes, addresses are kept. It asks first, before
  anything changes, whether to restore the backups of a release built before Stowage 0.74.0, which nothing
  proves; `--unrecorded` says yes, `--yes` does not
  ([A backup nothing proves](operations.md#a-backup-nothing-proves)).
- **A deployment lost** (its states gone, or removed): `create <slug> --from-set <time>` makes it
  again from a set of its slug ([A deployment made from a set](operations.md#a-deployment-made-from-a-set)).
- **Moving from another tool**: `backup import` builds a set from backups taken elsewhere, and
  `create <slug> --from-set <time>` makes the deployment from it.

Test the path once: `bootstrap` into a scratch directory, `doctor` there.

## Upgrades

A product's pin is one for the directory: every deployment of the product is made at it and
upgraded to it. Read first, then choose, then apply to one, then to the others:

```sh
stowage-deploy releases alpha                  # what is newer than the pin, a yanked one marked
stowage-deploy changelog alpha --to 1.3.0      # what changes on the way
stowage-deploy pin alpha 1.3.0                 # the changelog again, then the pin moved; nothing applied
stowage-deploy upgrade acme-test               # a backup set first, then each unit that moves
stowage-deploy check acme-test
stowage-deploy upgrade --all --product alpha   # the others
```

An upgrade never goes back: the boxes refuse a release that does not come after theirs. To take a
deployment back, restore the set the upgrade made first (`restore <slug> --set <time>`, the time
the upgrade printed as it took it), and `pin` the earlier version for the deployments made after.

## Disconnected sites

Stowage's `mirror export` and `mirror import` carry a release into a site's own registry
([Stowage's mirror.md](https://github.com/norvexlabs/stowage/blob/main/docs/mirror.md)): its
installs and upgrades then read that registry. stowage-deploy reads the release from a registry
too: point the pin's installer repository at the site's registry (`pin … --from
<site registry>/<name>-installer`, `REGISTRY_CA_FILE` its CA).

Not covered yet: the OpenTofu package and the providers the roots need are fetched from the
registry and from the providers' own sources ([The provider mirror](operations.md#the-provider-mirror));
a site without internet needs both brought in by hand until stowage-deploy carries them.
