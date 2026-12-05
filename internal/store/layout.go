package store

import (
	"sort"
	"strings"
)

// Layout is the keys of every object under a state prefix (docs/operations.md, "Store"). A ref is
// a unit's state as <unit>[.<name>] (a repeated unit's instance by its name).
type Layout struct{ Prefix string }

func (l Layout) dir(slug string) string { return l.Prefix + "/" + slug + "/" }

// Deployment is a deployment's record.
func (l Layout) Deployment(slug string) string { return l.dir(slug) + "deployment.json" }

// State is a unit's OpenTofu state (encrypted by OpenTofu).
func (l Layout) State(slug, ref string) string { return l.dir(slug) + ref + ".tfstate" }

// Sealed is a root's sealed file, kept for its unit's state (a repeated unit's instance its own).
func (l Layout) Sealed(slug, ref, file string) string { return l.dir(slug) + ref + "." + file }

// Export is a box's secrets export in the set taken at time: the one its backup is restored into.
func (l Layout) Export(slug, time, ref, box string) string {
	return l.Backups(slug) + time + "/" + ref + "." + box + ".export.age"
}

// Backups is where a deployment's backup sets are, each under its time.
func (l Layout) Backups(slug string) string { return l.dir(slug) + "backups/" }

// Backup is a box's backup in the set taken at time.
func (l Layout) Backup(slug, time, ref, box string) string {
	return l.Backups(slug) + time + "/" + ref + "." + box + ".age"
}

// Claim is the object a backup creates first, by a conditional create, to take time's set for itself.
func (l Layout) Claim(slug, time string) string { return l.Backups(slug) + time + "/claimed" }

// Set is the description of the backup set taken at time.
func (l Layout) Set(slug, time string) string { return l.Backups(slug) + time + "/set.json" }

// OperatorFiles is the operator's files, sealed for AGE_RECIPIENTS.
func (l Layout) OperatorFiles() string { return l.Prefix + "/operator/files.tar.age" }

// BackupIdentity is the backup identity's private key, sealed for AGE_RECIPIENTS.
func (l Layout) BackupIdentity() string { return l.Prefix + "/operator/backup-identity.age" }

// BackupRecipient is the backup identity's public key, in clear.
func (l Layout) BackupRecipient() string { return l.Prefix + "/operator/backup-identity.pub" }

// Slugs is the deployments among keys (a listing of the prefix): those with a record.
func (l Layout) Slugs(keys []string) []string {
	var out []string
	for _, k := range keys {
		rest, ok := strings.CutPrefix(k, l.Prefix+"/")
		if !ok {
			continue
		}
		if slug, ok := strings.CutSuffix(rest, "/deployment.json"); ok && slug != "" && !strings.Contains(slug, "/") && slug != "operator" {
			out = append(out, slug)
		}
	}
	sort.Strings(out)
	return out
}
