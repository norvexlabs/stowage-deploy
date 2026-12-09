#!/usr/bin/env bash
# Records docs/img/demo.gif: one stowage-deploy cycle, run for real by VHS (demo.tape) against a
# throwaway TrueNAS SCALE VM — release 1.0.0, create (its plan shown, confirmed), check, backup,
# release 1.0.1 and upgrade (a backup set first), show, check, remove (the slug typed back), list.
#
# The product is the fictional notes: Stowage's examples/minimal with its kairos shape (as Stowage's
# test/lib.sh new_project makes it with KAIROS=1), and the OpenTofu package of docs/demo/notes/
# (its root, its lock file, its stowage-deploy.yaml) added to its spec, the VM module vendored from
# its signed package by digest. As Stowage's test/e2e-vm.sh does, 1.0.0 is shipped with its disk to
# a zot on this host's loopback, then carried into a site's mirror (TLS of its own CA, anonymous
# reads) on the address the VM reaches this host at, and 1.0.1 after it, both before the recording:
# stowage-deploy, the root and the VM read the mirror alone.
#
# The operator's directory is /var/tmp/stowage-deploy-demo (refused when it exists), so the paths
# the commands print name no one's home: its .env (STATE_STORE=local, the states and backups in
# its .state), a throwaway SSH key and age identity, a random state passphrase, all 0600 and never
# printed. The recording runs in a container of VHS with ssh, gpg, gpgv and xorriso (Dockerfile here), on
# the host's network, tofu, stowage and stowage-deploy mounted, HOME the operator's directory.
#
# Whatever step fails, nothing is left: `stowage-deploy remove --yes` while the deployment exists,
# then TrueNAS's API (the VM of the slug's name stopped and deleted, its zvol and staging dataset
# deleted recursively), the registries, the recorder's image, the operator's directory and the run's
# caches; the images pulled to build them (VHS's, zot's, postgres', the OS build's) are kept as
# Docker's cache. The GIF is copied only once the log the tape writes shows every command exiting
# 0, `check` after the upgrade (a hidden repeat of the one shown, its output kept) the box itself
# saying it runs 1.0.1, two backup sets in the store
# before the remove, the deployment gone, and TrueNAS no VM or dataset of its name.
#
# The GIF shows the addresses of the run as they are: the mirror's (this host's, toward TrueNAS)
# with its port, and DEMO_ADDRESS; nothing else of the network (no host name, no dataset).
#
# Needs: Docker, network access (the OpenTofu registry; GitHub's releases: the provider, age;
# ghcr.io: the VM module, VHS; Docker Hub and the images' registries: zot, postgres, the OS build's), about 15 GB on disk under XDG_CACHE_HOME and /var/tmp, ./bin/stowage-deploy (make
# build), a Stowage checkout with ./bin/stowage built (make build there), OpenTofu 1.13 or later,
# jq, ping, Python's websocket-client, genisoimage (Stowage's vm_env asks for it), and on TrueNAS
# the pool (DEMO_POOL, else STOWAGE_VM_ENV's) holding the parent dataset STOWAGE_VM_ENV names.
# Environment:
#
#   STOWAGE_VM_ENV  required: Stowage's VM file (test/vm.sh's vm_env reads it; never copied or
#                   printed): TRUENAS_URL, TRUENAS_API_KEY, TF_VAR_parent_dataset, TF_VAR_nic_attach…
#   DEMO_ADDRESS    required: the VM's static IPv4 address with its prefix (a.b.c.d/nn), out of
#                   every DHCP pool, answering no ping
#   DEMO_GATEWAY    required: its gateway (IPv4)
#   DEMO_DNS        required: its DNS servers (IPv4, comma-separated)
#   DEMO_POOL       the TrueNAS pool the VM goes in (default STOWAGE_VM_ENV's TF_VAR_pool)
#   STOWAGE_SRC     the Stowage checkout (default ~/stowage)
#   TOFU            OpenTofu 1.13 or later (default: the first such tofu on PATH or in
#                   ~/.cache/terraform-provider-stowage-tools/*/)
#   STOWAGE_DEPLOY  the stowage-deploy binary (default ./bin/stowage-deploy)
#
#   STOWAGE_VM_ENV=<file> DEMO_ADDRESS=a.b.c.d/nn DEMO_GATEWAY=a.b.c.1 DEMO_DNS=a.b.c.1 [DEMO_POOL=p] bash docs/demo/record.sh
set -euo pipefail

PG=postgres:18-alpine@sha256:123b17998ccaf47e53b502e8c6a1e79afd8f579c6f3eec83c563da026f957395
# terraform-stowage-vm 0.2.0's signed module package.
VM_MODULE=ghcr.io/norvexlabs/terraform-stowage-vm@sha256:8d110e462e1cfedf603f8e34156fbf4df6ed3493488071287b12f4584b4ccd87
SLUG=notes-demo
# The module names the TrueNAS VM, its zvol and its staging dataset by the slug without its dashes.
VMNAME=notesdemo
OP=/var/tmp/stowage-deploy-demo
VHS=stowage-deploy-demo-vhs
DEMO=$(cd "$(dirname "$0")" && pwd)
DEPLOY_REPO=$(cd "$DEMO/../.." && pwd)
DEPLOY_BIN=${STOWAGE_DEPLOY:-$DEPLOY_REPO/bin/stowage-deploy}

refuse() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
ipv4() { [[ $1 =~ ^(25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])(\.(25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])){3}$ ]]; }

# What the run needs, before anything starts.
if ! [[ ${DEMO_ADDRESS:-} == */* && ${DEMO_ADDRESS#*/} =~ ^([89]|[12][0-9]|3[0-2])$ ]] || ! ipv4 "${DEMO_ADDRESS%/*}"; then
	refuse "DEMO_ADDRESS=a.b.c.d/nn is required: the VM's static IPv4 address with its prefix (see the head of $0)"
fi
ipv4 "${DEMO_GATEWAY:-}" || refuse "DEMO_GATEWAY is required: the VM's IPv4 gateway"
[[ -n ${DEMO_DNS:-} ]] || refuse "DEMO_DNS is required: the VM's DNS servers, IPv4, comma-separated"
IFS=, read -r -a dns <<<"$DEMO_DNS"
for d in "${dns[@]}"; do ipv4 "$d" || refuse "DEMO_DNS: $d is not an IPv4 address"; done
[[ -x $DEPLOY_BIN ]] || refuse "$DEPLOY_BIN is missing: run make build"
DEPLOY_BIN=$(realpath "$DEPLOY_BIN")
STOWAGE_SRC=$(cd "${STOWAGE_SRC:-$HOME/stowage}" 2>/dev/null && pwd) || refuse "STOWAGE_SRC: no Stowage checkout"
[[ -r $STOWAGE_SRC/test/lib.sh && -r $STOWAGE_SRC/test/vm.sh ]] || refuse "$STOWAGE_SRC: no test/lib.sh or test/vm.sh"
for t in jq ping ssh-keygen; do command -v "$t" >/dev/null || refuse "$t is needed"; done
# tofu_ok <tofu>: OpenTofu 1.13 or later, a release (no pre-release suffix).
tofu_ok() {
	local v
	v=$("$1" version -json 2>/dev/null | jq -r .terraform_version) || return 1
	[[ $v =~ ^[0-9]+\.[0-9]+\.[0-9]+$ && $(printf '%s\n' 1.13.0 "$v" | sort -V | head -n1) == 1.13.0 ]]
}
if [[ -z ${TOFU:-} ]]; then
	for t in "$(command -v tofu || true)" "$HOME"/.cache/terraform-provider-stowage-tools/*/tofu; do
		if [[ -x $t ]] && tofu_ok "$t"; then TOFU=$t && break; fi
	done
	[[ -n ${TOFU:-} ]] || refuse "no OpenTofu 1.13 or later on PATH or in ~/.cache/terraform-provider-stowage-tools: give it as TOFU=<path>"
fi
TOFU=$(command -v "$TOFU") || refuse "TOFU: no such program"
TOFU=$(realpath "$TOFU")
tofu_ok "$TOFU" || refuse "TOFU: $TOFU is not OpenTofu 1.13 or later (a release)"
# Every step runs the tofu checked here, Stowage's on this host too: it alone, first on PATH.
TOFU_DIR=$(mktemp -d "${TMPDIR:-/var/tmp}/stowage-deploy-demo-tofu.XXXXXX")
trap 'rm -rf "$TOFU_DIR"' EXIT # until lib.sh's cleanup takes it over
ln -s "$TOFU" "$TOFU_DIR/tofu"
PATH=$TOFU_DIR:$PATH
[[ ! -e $OP ]] || refuse "$OP exists: remove it first"

# shellcheck source=/dev/null # Stowage's test helpers, from the checkout given
. "$STOWAGE_SRC/test/vm.sh"
vm_env
# The pool the VM goes in: DEMO_POOL, else STOWAGE_VM_ENV's.
TRUENAS_POOL=${DEMO_POOL:-$POOL}
# shellcheck source=/dev/null
. "$STOWAGE_SRC/test/lib.sh"
CLEANUP+=("rm -rf '$TOFU_DIR'")
[[ $TRUENAS_ENDPOINT == wss://* ]] ||
	fail "STOWAGE_VM_ENV's TRUENAS_URL must be https://: stowage-deploy takes TrueNAS's API over wss:// alone"

mkdir -m 0700 "$OP" || fail "$OP"
ZVOL=$TRUENAS_POOL/$DATASET/$VMNAME
STAGING=$ZVOL-staging
PURGE= # set once the preflight found nothing of the run's names on TrueNAS
BOX_NAME=stowage-deploy-demo-$RUN
# The recorder's container: the host's network (the mirror, the VM, the OpenTofu registry, GitHub),
# this user, the operator's directory at its own path and as HOME, the three programs mounted; a
# passwd entry for this user, which ssh needs.
BOX_ARGS=(--network host --user "$(id -u):$(id -g)" -v "$WORK/passwd:/etc/passwd:ro" -v "$OP:$OP" -w "$OP" -e HOME="$OP"
	-v "$TOFU:/usr/local/bin/tofu:ro" -v "$STOWAGE:/usr/local/bin/stowage:ro" -v "$DEPLOY_BIN:/usr/local/bin/stowage-deploy:ro")
# in_box <program> <args…>: a program of the recorder's image, run as the recording runs it.
in_box() { docker run --rm --name "$BOX_NAME-x" "${BOX_ARGS[@]}" --entrypoint "$1" "$VHS" "${@:2}"; }

# demo_remove: the deployment removed by stowage-deploy, its lock first taken away (the recorder is
# gone by then), while its record exists.
demo_remove() {
	[[ -e $OP/.state/stowage-deploy/$SLUG/deployment.json ]] || return 0
	docker image inspect "$VHS" >/dev/null 2>&1 || { echo "no recorder image to remove $SLUG with: the TrueNAS API removes it" >&2; return 0; }
	in_box stowage-deploy unlock "$SLUG" --yes >>"$WORK/cleanup.log" 2>&1 || true
	in_box stowage-deploy remove "$SLUG" --yes >>"$WORK/cleanup.log" 2>&1 ||
		{ tail -30 "$WORK/cleanup.log" >&2; echo "stowage-deploy remove $SLUG failed: the TrueNAS API removes what is left" >&2; }
}
# truenas_purge: whatever is left on TrueNAS of the run's names — the VM stopped then deleted, its
# zvol and staging dataset deleted with their snapshots. Each failure is said, naming what to
# delete by hand.
truenas_purge() {
	local ids id ds deadline
	ids=$(truenas_api vm.query "$(jq -cn --arg n "$VMNAME" '[[["name", "=", $n]]]')" | jq -r '.[].id') ||
		{ echo "TrueNAS's VMs could not be listed: look for the VM $VMNAME by hand" >&2; ids=; }
	for id in $ids; do
		truenas_api vm.stop "[$id, {\"force\": true, \"force_after_timeout\": true}]" >/dev/null || true
		deadline=$((SECONDS + 180))
		until [[ $(truenas_api vm.query "[[[\"id\", \"=\", $id]]]" | jq -r '.[0].status.state') == STOPPED ]] || ((SECONDS > deadline)); do
			sleep 5
		done
		truenas_api vm.delete "[$id, {\"zvols\": false, \"force\": true}]" >/dev/null ||
			echo "the VM $VMNAME ($id) is left on TrueNAS: delete it by hand" >&2
	done
	for ds in "$ZVOL" "$STAGING"; do
		[[ $(truenas_api pool.dataset.query "$(jq -cn --arg d "$ds" '[[["id", "=", $d]]]')" | jq length) == 0 ]] && continue
		truenas_api pool.dataset.delete "$(jq -cn --arg d "$ds" '[$d, {recursive: true, force: true}]')" >/dev/null ||
			echo "the dataset ${ds##*/} under TF_VAR_parent_dataset on $TRUENAS_POOL is left on TrueNAS: delete it by hand" >&2
	done
}
demo_cleanup() {
	docker rm -f "$BOX_NAME" "$BOX_NAME-x" >/dev/null 2>&1 || true
	if [[ -n $PURGE ]]; then
		demo_remove
		truenas_purge
	fi
	rm -rf "$OP"
	docker rmi "$VHS" >/dev/null 2>&1 || true
	remove_registry_images
}
CLEANUP+=(demo_cleanup)

step "preflight: TrueNAS's pool and parent dataset, nothing of the run's names, the address free"
[[ $(truenas_api pool.query "$(jq -cn --arg p "$TRUENAS_POOL" '[[["name", "=", $p]]]')" | jq length) == 1 ]] ||
	fail "TrueNAS has no pool $TRUENAS_POOL"
[[ $(truenas_api pool.dataset.query "$(jq -cn --arg d "$TRUENAS_POOL/$DATASET" '[[["id", "=", $d]]]')" | jq length) == 1 ]] ||
	fail "the pool $TRUENAS_POOL has no dataset of STOWAGE_VM_ENV's TF_VAR_parent_dataset"
[[ $(truenas_api vm.query "$(jq -cn --arg n "$VMNAME" '[[["name", "=", $n]]]')") == '[]' ]] ||
	fail "TrueNAS has a VM named $VMNAME: this run would remove it at its end"
[[ $(truenas_api pool.dataset.query "$(jq -cn --arg z "$ZVOL" --arg s "$STAGING" '[[["id", "in", [$z, $s]]]]')") == '[]' ]] ||
	fail "the dataset $VMNAME or $VMNAME-staging is under TF_VAR_parent_dataset: this run would remove it at its end"
! ping -c 2 -W 2 "${DEMO_ADDRESS%/*}" >/dev/null 2>&1 || fail "${DEMO_ADDRESS%/*} answers a ping: DEMO_ADDRESS must be free"
PURGE=1

step "the recorder's image, and the tape checked by VHS (before the long steps)"
docker build -q -t "$VHS" "$DEMO" >/dev/null || fail "the recorder's image"
mkdir -p "$WORK/tape"
sed "s|@OUT@|$OP/out|g; s|@SLUG@|$SLUG|g; s|@FROM@|registry.invalid/notes/notes-installer|g; s|@ADDRESS@|$DEMO_ADDRESS|g" "$DEMO/demo.tape" >"$WORK/tape/demo.tape"
docker run --rm -v "$WORK/tape:$WORK/tape:ro" "$VHS" validate "$WORK/tape/demo.tape" || fail "VHS refuses docs/demo/demo.tape"

step "zot; notes (examples/minimal, kairos shape) with its OpenTofu package"
start_zot
KAIROS=1 new_project "$PG"
cp -r "$DEMO/notes/." "$P/"
python3 - "$P/stowage.yaml" "$VM_MODULE" <<'PY'
import sys
path, module = sys.argv[1:]
s = open(path).read()
assert "\nopentofu:" not in s
s = s.rstrip("\n") + f"\n\nopentofu:\n  dir: opentofu\n  modules:\n    vm: {module}\n"
open(path, "w").write(s)
PY
"${S[@]}" lock --update >/dev/null
"${S[@]}" lint

step "ship 1.0.0 with its disk (--disks) on stable"
"${S[@]}" ship --channel stable --disks 2>"$WORK/ship-1.0.0.log" || { tail -50 "$WORK/ship-1.0.0.log"; fail "ship 1.0.0"; }

step "notes-stow 1.0.0; the site's mirror, TLS of its own CA, on the address the VM reaches this host at; 1.0.0 into it"
vm_ctl 1.0.0
vm_mirror
mirror "$WORK/r1.oci.tar" --disks qcow2
grep -q '^Exported notes 1.0.0' "$WORK/r1.oci.tar.txt" || { cat "$WORK/r1.oci.tar.txt"; fail "export of 1.0.0"; }

step "ship 1.0.1 on stable, into the mirror"
printf '1.0.1\n' >"$P/VERSION"
printf '### Changed\n- Release 1.0.1.\n' >"$P/changes/1.0.1.md"
"${S[@]}" ship --channel stable 2>"$WORK/ship-1.0.1.log" || { tail -50 "$WORK/ship-1.0.1.log"; fail "ship 1.0.1"; }
mirror "$WORK/r2.oci.tar" --disks none
grep -q '^Exported notes 1.0.1' "$WORK/r2.oci.tar.txt" || { cat "$WORK/r2.oci.tar.txt"; fail "export of 1.0.1"; }

step "the operator's directory: .env, the stack, a throwaway SSH key and age identity"
tool age-keygen "$AGE_URL" "$AGE_SHA" age/age-keygen # here: its cleanup joins this run's
(
	umask 077
	mkdir "$OP/out" "$OP/stacks" "$OP/pins" "$OP/keys" "$OP/.ssh"
	ssh-keygen -q -t ed25519 -N '' -C "$SLUG" -f "$OP/.ssh/id_ed25519"
	"$BIN/age-keygen" -o "$OP/age.key" 2>/dev/null
	cp "$P/keys/release.pub" "$OP/keys/release.pub"
	cp "$MIRROR_CA" "$OP/mirror-ca.pem"
	cat >"$OP/.env" <<ENV
PROVIDER=truenas
TRUENAS_ENDPOINT=$TRUENAS_ENDPOINT
TRUENAS_API_KEY=$TRUENAS_API_KEY
TRUENAS_POOL=$TRUENAS_POOL
TRUENAS_PARENT_DATASET=$DATASET
TRUENAS_ATTACH=$BRIDGE
TRUENAS_GATEWAY=$DEMO_GATEWAY
TRUENAS_DNS=$DEMO_DNS
TRUENAS_INSECURE=$TN_INSECURE
STATE_STORE=local
STATE_DIR=.state
STATE_PASSPHRASE=$(token)
SSH_SOURCES=$MIRROR_IP/32
PUBLIC_ADDRESS=$MIRROR_IP
SSH_KEY_FILE=~/.ssh/id_ed25519
SSH_USER=ops
RELEASE_PUBLIC_KEY_FILES=keys/release.pub
REGISTRY_CA_FILE=mirror-ca.pem
AGE_RECIPIENTS=$("$BIN/age-keygen" -y "$OP/age.key")
AGE_IDENTITY_FILE=age.key
NOTES_REGISTRY=$SITE
NOTES_REGISTRY_CA_FILE=mirror-ca.pem
ENV
	printf 'format: 1\nstack: demo\nunits:\n  notes: { product: notes }\n' >"$OP/stacks/demo.yaml"
) || fail "the operator's directory"
grep -q '^AGE_RECIPIENTS=age1' "$OP/.env" || fail "no age recipient in .env"
{ docker run --rm --entrypoint cat "$VHS" /etc/passwd | awk -F: -v u="$(id -u)" '$3 != u' && printf 'operator:x:%d:%d:operator:%s:/bin/bash\n' "$(id -u)" "$(id -g)" "$OP"; } >"$WORK/passwd" ||
	fail "the recorder's passwd"

step "rehearse the first command, unrecorded: release 1.0.0 in the recorder (its pin removed after)"
in_box stowage-deploy release notes 1.0.0 --from "$SITE/notes-installer" >"$WORK/rehearse.log" 2>&1 || { cat "$WORK/rehearse.log"; fail "release 1.0.0, rehearsed"; }
rm "$OP/pins/notes.env" || fail "the rehearsal's pin"

step "record (an hour or more: the VM's first install, a backup, its upgrade, its removal)"
sed "s|@OUT@|$OP/out|g; s|@SLUG@|$SLUG|g; s|@FROM@|$SITE/notes-installer|g; s|@ADDRESS@|$DEMO_ADDRESS|g" "$DEMO/demo.tape" >"$OP/out/demo.tape"
if ! docker run --rm --name "$BOX_NAME" "${BOX_ARGS[@]}" "$VHS" "$OP/out/demo.tape" >"$WORK/vhs.log" 2>&1; then
	tail -20 "$WORK/vhs.log"
	cat "$OP/out/tape.log" 2>/dev/null || true
	in_box stowage-deploy logs "$SLUG" 2>&1 | tail -40 || true
	fail "the recording"
fi

step "check what the recording shows"
log=$OP/out/tape.log
for c in "stowage-deploy release notes 1.0.0 --from $SITE/notes-installer" "stowage-deploy create $SLUG -t demo --address $DEMO_ADDRESS" \
	"stowage-deploy check $SLUG" "stowage-deploy backup $SLUG" "stowage-deploy release notes 1.0.1" "stowage-deploy upgrade $SLUG" \
	"stowage-deploy show $SLUG" "stowage-deploy remove $SLUG" "stowage-deploy list"; do
	grep -qxF $'0\t'"$c" "$log" || { cat "$log"; fail "\`$c\` did not run at the prompt, or did not exit 0"; }
done
[[ -z $(awk -F '\t' '$1 != "0"' "$log") ]] || { cat "$log"; fail "a command of the recording exited non-zero"; }
[[ $(grep -c $'^0\tstowage-deploy check '"$SLUG"'$' "$log") == 2 ]] || { cat "$log"; fail "check did not run twice (before and after the upgrade)"; }
checked=$(sed 's/\x1b\[[0-9;]*m//g' "$OP/out/check.txt")
[[ $checked == *"notes-stow status: 1.0.1 installed"* ]] || { echo "$checked"; fail "after the upgrade, the box did not say it runs 1.0.1 installed"; }
[[ $(grep -c '/set\.json$' "$OP/out/sets.txt") == 2 ]] || { cat "$OP/out/sets.txt"; fail "the store did not hold two backup sets before the remove (the backup's, the upgrade's)"; }
[[ ! -e $OP/.state/stowage-deploy/$SLUG/deployment.json ]] || fail "the deployment's record is still in the store after the remove"
[[ $(truenas_api vm.query "$(jq -cn --arg n "$VMNAME" '[[["name", "=", $n]]]')") == '[]' ]] || fail "TrueNAS still has the VM $VMNAME after the remove"
[[ $(truenas_api pool.dataset.query "$(jq -cn --arg z "$ZVOL" --arg s "$STAGING" '[[["id", "in", [$z, $s]]]]')") == '[]' ]] ||
	fail "the dataset $VMNAME or $VMNAME-staging is still on TrueNAS after the remove"
[[ -s $OP/out/demo.gif ]] || fail "no GIF"
mkdir -p "$DEPLOY_REPO/docs/img"
cp "$OP/out/demo.gif" "$DEPLOY_REPO/docs/img/demo.gif"
echo "PASS: docs/img/demo.gif"
