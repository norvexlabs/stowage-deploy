package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/testutil"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
)

// TestMain runs OpenTofu through a shim that lowers the cost of the state's key derivation, so the
// flow tests stay fast: the contract's pbkdf2 key provider (600000 rounds of SHA-512) costs ~0.4 s
// of CPU on every run that reads or writes a state or a plan. The shim adds the
// cheapest parameters OpenTofu accepts (200000 rounds of SHA-256) to the key provider block the
// tool gives in TF_ENCRYPTION: the state and the plans stay encrypted with pbkdf2 and aes_gcm,
// enforced, under the contract's names. A TF_ENCRYPTION without the contract's key provider block
// fails the run, so a change of the block is never tested through a shim that no longer applies.
// internal/unit proves the contract's block itself, at its own cost.
func TestMain(m *testing.M) {
	os.Exit(runWithShim(m))
}

func runWithShim(m *testing.M) int {
	bin, err := exec.LookPath("tofu")
	if err != nil {
		return m.Run() // the flow tests skip (or fail: testutil.NeedTofu)
	}
	if bin, err = filepath.Abs(bin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dir, err := os.MkdirTemp("", "stowage-deploy-tofu-shim-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(dir)
	shim := filepath.Join(dir, "tofu")
	if err := testutil.WriteExecutable(shim, []byte(tofuShim(bin))); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	tofu.Binary = shim
	return m.Run()
}

// shimBlock is the head of the contract's key provider block, as unit.Encryption writes it.
const shimBlock = `key_provider "pbkdf2" "state" {`

// shimNext is the head of the key provider block a rekey adds, made as cheap.
const shimNext = `key_provider "pbkdf2" "state_next" {`

func tofuShim(bin string) string {
	return `#!/bin/bash
head='` + shimBlock + `'
if [ -n "${TF_ENCRYPTION+x}" ]; then
	case "$TF_ENCRYPTION" in
	*"$head"*) ;;
	*) echo "tofu shim: TF_ENCRYPTION lacks $head" >&2; exit 97 ;;
	esac
	nl='
'
	cheap="${nl}  iterations    = 200000${nl}  hash_function = \"sha256\""
	export TF_ENCRYPTION="${TF_ENCRYPTION/"$head"/"$head$cheap"}"
	next='` + shimNext + `'
	export TF_ENCRYPTION="${TF_ENCRYPTION/"$next"/"$next$cheap"}"
fi
# What the unit's OpenTofu was given of the test clouds' keys, for flows.keys.
if [ -n "${TF_DATA_DIR:-}" ]; then
	unit="${TF_DATA_DIR#*/tofu/}"
	given="${TF_DATA_DIR%"/tofu/$unit"}/given"
	[ -d "$given" ] || mkdir -p "$given"
	echo "${LOCAL_KEY:+local}${FAR_KEY:+far} ${CLOUD_TOKEN:-}" >> "$given/${unit//\//-}"
fi
exec '` + strings.ReplaceAll(bin, "'", `'\''`) + `' "$@"
`
}
