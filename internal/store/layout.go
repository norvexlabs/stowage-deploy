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

// Lock is a deployment's lock: the run changing it holds it.
func (l Layout) Lock(slug string) string { return l.dir(slug) + "lock" }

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

// RetiredIdentities is the backup identities replaced by a recipient's removal, one private key a
// line, sealed for AGE_RECIPIENTS: what the sets encrypted to them are restored with.
func (l Layout) RetiredIdentities() string {
	return l.Prefix + "/operator/backup-identity.retired.age"
}

// SealedFor is the AGE_RECIPIENTS the operator's sealed objects are sealed for, one a line, in clear.
func (l Layout) SealedFor() string { return l.Prefix + "/operator/recipients" }

// OperatorLock is the operator's lock: the run sealing the operator's objects holds it.
func (l Layout) OperatorLock() string { return l.Prefix + "/operator/lock" }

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
