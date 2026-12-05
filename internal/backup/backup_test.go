package backup

import (
	"archive/tar"
	"bytes"
	"sort"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/norvexlabs/stowage-deploy/internal/operator"
)

// Archive is a backup as Stowage streams one: a tar of age-encrypted objects, the dump last.
func Archive(t *testing.T, to age.Recipient, objects map[string]string, plain ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	add := func(name string, data []byte) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg})
		tw.Write(data)
	}
	var names []string
	for n := range objects {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		sealed, err := operator.Seal([]byte(objects[n]), []age.Recipient{to})
		if err != nil {
			t.Fatal(err)
		}
		add(n, sealed)
	}
	for _, n := range plain {
		add(n, []byte("not encrypted"))
	}
	tw.Close()
	return b.Bytes()
}

func TestAnArchiveIsEveryObjectOpenedToItsEndWithTheBackupIdentity(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	other, _ := age.GenerateX25519Identity()
	good := Archive(t, id.Recipient(), map[string]string{"etc.tar.zst.age": "etc", "db.pgdump.age": "db"})
	if n, err := Objects(good, id); err != nil || n != 2 {
		t.Fatalf("a whole archive: %d %v", n, err)
	}
	if _, err := Objects(good, other); err == nil || !strings.Contains(err.Error(), "does not open") {
		t.Fatalf("another identity: %v", err)
	}
	if _, err := Objects(Archive(t, id.Recipient(), map[string]string{"a.age": "a"}, "b"), id); err == nil || !strings.Contains(err.Error(), "no age file") {
		t.Fatalf("a plain object: %v", err)
	}
	if _, err := Objects(good[:len(good)/2], id); err == nil {
		t.Fatal("an archive cut short taken whole")
	}
	if _, err := Objects(Archive(t, id.Recipient(), nil), id); err == nil {
		t.Fatal("an archive with no object taken")
	}
}

func TestTheSetsAreThoseWithTheirDescriptionTheLatestLast(t *testing.T) {
	got := Times("p/acme/backups/", []string{
		"p/acme/backups/20261204-120000/set.json", "p/acme/backups/20261203-090000/set.json",
		"p/acme/backups/20261205-000000/hub.hub.age", "p/acme/backups/x/set.json", "p/other/backups/20261206-000000/set.json",
	})
	if strings.Join(got, ",") != "20261203-090000,20261204-120000" {
		t.Fatalf("%v", got)
	}
}

func TestABackupRunsJSONLineIsItsLast(t *testing.T) {
	in, err := ParseInfo("progress\n{\"object\":\"o\",\"sha256\":\"ab\",\"bytes\":3,\"release\":{\"version\":\"1.0.0\",\"revision\":1}}\n")
	if err != nil || in.Object != "o" || in.SHA256 != "ab" || in.Release.Version != "1.0.0" {
		t.Fatalf("%+v %v", in, err)
	}
	if _, err := ParseInfo("{\"object\":\"o\"}"); err == nil {
		t.Fatal("no sha256 taken")
	}
	if _, err := ParseInfo("nothing"); err == nil {
		t.Fatal("no line taken")
	}
}

// Only a marked export makes an install made again: the top-level mapping's export key, true, read
// as YAML as Stowage reads it.
func TestAnExportIsMarkedByItsTopLevelKey(t *testing.T) {
	t.Parallel()
	for doc, ok := range map[string]bool{
		"export: true\nsecrets:\n  A: b\n": true, "secrets:\n  A: b\nexport: true\n": true, "export:   true  \n": true, "{export: true}": true,
		"secrets:\n  A: b\n": false, "export: false\n": false, "secrets:\n  note: export: true\n": false,
		"secrets:\n  note: |\n    x\nexport: true\n": true, "note: |\n  export: true\n": false, "export: \"true\"\n": false,
		"export: yes\n": false, "- export: true\n": false, "export: [true\n": false, "": false,
	} {
		if IsExport([]byte(doc)) != ok {
			t.Errorf("%q", doc)
		}
	}
}

func TestAKeyValueOutputIsReadLineByLine(t *testing.T) {
	kv := KeyValues("ca_sha256=ab\nnoise\n node_ok=yes \nbad key=x\n=v\n")
	if len(kv) != 2 || kv["ca_sha256"] != "ab" || kv["node_ok"] != "yes" {
		t.Fatalf("%v", kv)
	}
}
