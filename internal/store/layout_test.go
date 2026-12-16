package store

import (
	"reflect"
	"testing"
)

// Every key is the store's documented layout (docs/operations.md, "Store").
func TestTheKeysAreTheDocumentedLayout(t *testing.T) {
	l := Layout{Prefix: "p"}
	for got, want := range map[string]string{
		l.Deployment("acme"):        "p/acme/deployment.json",
		l.Lock("acme"):              "p/acme/lock",
		l.State("acme", "gateway"):  "p/acme/gateway.tfstate",
		l.State("acme", "relay.r1"): "p/acme/relay.r1.tfstate",
		l.Export("acme", "20261204-120000", "relay.r1", "relay"): "p/acme/backups/20261204-120000/relay.r1.relay.export.age",
		l.Backup("acme", "20261204-120000", "ai", "ai"):          "p/acme/backups/20261204-120000/ai.ai.age",
		l.Set("acme", "20261204-120000"):                         "p/acme/backups/20261204-120000/set.json",
		l.OperatorFiles():                                        "p/operator/files.tar.age",
		l.BackupIdentity():                                       "p/operator/backup-identity.age",
		l.BackupRecipient():                                      "p/operator/backup-identity.pub",
		l.RetiredIdentities():                                    "p/operator/backup-identity.retired.age",
		l.SealedFor():                                            "p/operator/recipients",
		l.OperatorLock():                                         "p/operator/lock",
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

// The deployments are the records under the prefix alone: never another prefix's, a backup's
// description, or a record nested deeper.
func TestTheDeploymentsAreTheRecordsUnderThePrefix(t *testing.T) {
	l := Layout{Prefix: "p"}
	got := l.Slugs([]string{
		"p/b/deployment.json", "p/a/deployment.json", "p/a/gateway.tfstate", "px/c/deployment.json",
		"p/a/backups/t/deployment.json", "p/operator/files.tar.age", "p/deployment.json",
	})
	if !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("got %v", got)
	}
}
