package identity

import (
	"regexp"
	"strings"
)

var fingerprintForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// IsSigner reports whether s is a signed_by: a public key's sha256:, or a release
// workflow's name (Identity.String).
func IsSigner(s string) bool { return fingerprintForm.MatchString(s) || IsWorkflow(s) }

// IsWorkflow reports whether s is a release workflow's name (Identity.String).
func IsWorkflow(s string) bool {
	rest, ok := strings.CutPrefix(s, "https://github.com/")
	if !ok {
		return false
	}
	repo, rest, ok := strings.Cut(rest, "/.github/workflows/")
	workflow, tag, cut := strings.Cut(rest, "@refs/tags/")
	return ok && cut && repositoryForm.MatchString(repo) && workflowForm.MatchString(workflow) && tagForm.MatchString(tag)
}
