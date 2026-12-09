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
stowage-deploy init alpha --from registry.example/acme/alpha-installer --key release.pub --cloud truenas
$EDITOR .env                                   # fill each empty key: its meaning is above it
stowage-deploy doctor                          # each check; fix what it names, run it again
stowage-deploy create acme --stack solo        # doctor first, then the stack's units
stowage-deploy check acme
```

`init` writes `.env` with every key the tool, the cloud and the product need, the product's stacks
under `stacks/`, its release key under `keys/` and its first pin under `pins/`. Make an age key
for `AGE_RECIPIENTS` before `doctor` (`age-keygen -pq -o ~/.config/sops/age/keys.txt`): the
operator's files and the backup identity are sealed for it. A second product joins the same
directory with `stowage-deploy pin <product> <version> --from …` and its keys added to `.env`
(`doctor` names any missing).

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
cloud's or the store's keys. With these two, everything else comes back from the store.

- **This machine lost**: on a new one, in an empty directory, give the cloud's keys in the
  environment and run `stowage-deploy bootstrap` ([Bootstrap](operations.md#bootstrap)): `.env`,
  `stacks/`, `pins/` and every sealed file come back. Then `stowage-deploy doctor`.
- **A deployment broken**: `stowage-deploy restore <slug>` takes its last set (`--set <time>` an
  earlier one): everything is checked before anything changes, addresses are kept.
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
