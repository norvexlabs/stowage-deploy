package backup

import (
	"archive/tar"
	"bytes"
	"io"
	"regexp"
	"sort"
	"strconv"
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
	if n, err := Objects(bytes.NewReader(good), id); err != nil || strings.Join(n, ",") != "db.pgdump.age,etc.tar.zst.age" {
		t.Fatalf("a whole archive: %v %v", n, err)
	}
	if _, err := Objects(bytes.NewReader(good), other); err == nil || !strings.Contains(err.Error(), "does not open") {
		t.Fatalf("another identity: %v", err)
	}
	if _, err := Objects(bytes.NewReader(Archive(t, id.Recipient(), map[string]string{"a.age": "a"}, "b")), id); err == nil || !strings.Contains(err.Error(), "no age file") {
		t.Fatalf("a plain object: %v", err)
	}
	if _, err := Objects(bytes.NewReader(good[:len(good)/2]), id); err == nil {
		t.Fatal("an archive cut short taken whole")
	}
	if _, err := Objects(bytes.NewReader(Archive(t, id.Recipient(), nil)), id); err == nil {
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

// An export's secret is its top-level secrets mapping's, as written (a number's text kept); an
// empty, null or nested one, one under another key or a file that does not read is not held.
func TestAnExportsSecretIsItsSecretsKey(t *testing.T) {
	t.Parallel()
	for doc, want := range map[string]string{
		"export: true\nsecrets:\n  ADMIN: s3cret\n":  "s3cret",
		"export: true\nsecrets:\n  ADMIN: 0123\n":    "0123",
		"export: true\nsecrets:\n  ADMIN: \"0x1\"\n": "0x1",
		"export: true\nsecrets:\n  ADMIN: ~\n":       "",
		"export: true\nsecrets:\n  ADMIN: \"\"\n":    "",
		"export: true\nsecrets:\n  ADMIN: [a]\n":     "",
		"export: true\nsecrets:\n  OTHER: s3cret\n":  "",
		"export: true\nADMIN: s3cret\n":              "",
		"export: true\nsecrets: [\n":                 "",
	} {
		got, ok := ExportSecret([]byte(doc), "ADMIN")
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", doc, got, ok)
		}
	}
}

func TestAKeyValueOutputIsReadLineByLine(t *testing.T) {
	kv := KeyValues("ca_sha256=ab\nnoise\n node_ok=yes \nbad key=x\n=v\n")
	if len(kv) != 2 || kv["ca_sha256"] != "ab" || kv["node_ok"] != "yes" {
		t.Fatalf("%v", kv)
	}
}

func TestABackupsReleaseIsReadFromItsLastObjectsName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"notes-full-20261010T030000Z-1.0.0-r1.pgdump.age":                    "1.0.0 1",
		"gw-volumes-20261010T030000Z-2026.12.3-r12.manifest.age":             "2026.12.3 12",
		"a-b-20261010T030000Z-1.0.0-rc1-r2.pgdump.age":                       "1.0.0-rc1 2",
		"a-b-20261010T030000Z-v-20261010T030000Z-x-r3.pgdump.age":            "v-20261010T030000Z-x 3",
		"notes-full-20261010T030000Z-1.0.0-r1.tar.zst.age":                   "",
		"notes-full-20261010T030000Z-1.0.0-r0.pgdump.age":                    "",
		"notes-full-20261010T030000Z-1.0.0-r01.pgdump.age":                   "",
		"notes-full-20261010T030000Z-1.0.0-rx.pgdump.age":                    "",
		"notes-full-20261010T030000Z-1.0.0.pgdump.age":                       "",
		"notes-full-20261010T030000Z--r1.pgdump.age":                         "",
		"notes-full-1.0.0-r1.pgdump.age":                                     "",
		"notes-full-20261010T030000Z-1.0.0-r+1.pgdump.age":                   "",
		"notes-full-20261010T030000Z-1.0.0-r99999999999999999999.pgdump.age": "",
	} {
		v, r, ok := Release(name)
		got := ""
		if ok {
			got = v + " " + strconv.Itoa(r)
		}
		if got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// Every name Stowage gives a backup reads back as its release; no name makes the reader fail.
func FuzzRelease(f *testing.F) {
	f.Add("notes", "full", "1.0.0", 1, true)
	f.Add("a-b", "volumes", "2026.12.3-rc.1", 40, false)
	f.Fuzz(func(t *testing.T, project, profile, version string, rev int, dump bool) {
		suffix := ".manifest.age"
		if dump {
			suffix = ".pgdump.age"
		}
		if !versionRe.MatchString(version) || rev < 1 || objectTime.MatchString(project+"-"+profile+"-") {
			_, _, _ = Release(project + profile + version + suffix)
			return
		}
		name := project + "-" + profile + "-20261010T030000Z-" + version + "-r" + strconv.Itoa(rev) + suffix
		v, r, ok := Release(name)
		if !ok || v != version || r != rev {
			t.Fatalf("%s: %q %d %v", name, v, r, ok)
		}
	})
}

// versionRe is a version as a release names one (model.ValidVersion's words).
var versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,127}$`)

// An archive made for other keys becomes the operator's: each object opened with the identity
// given and encrypted again to the recipients, in order under its name; its last object named.
func TestAnArchiveIsEncryptedAgainForTheOperator(t *testing.T) {
	t.Parallel()
	old, _ := age.GenerateX25519Identity()
	mine, _ := age.GenerateX25519Identity()
	in := Archive(t, old.Recipient(), map[string]string{"a.tar.zst.age": "volume", "b-20261010T030000Z-1.0.0-r1.pgdump.age": "dump"})
	var buf bytes.Buffer
	last, err := Reencrypt(bytes.NewReader(in), []age.Identity{old}, []age.Recipient{mine.Recipient()}, &buf, t.TempDir())
	out := buf.Bytes()
	if err != nil || last != "b-20261010T030000Z-1.0.0-r1.pgdump.age" {
		t.Fatalf("%q %v", last, err)
	}
	if n, err := Objects(bytes.NewReader(out), mine); err != nil || len(n) != 2 {
		t.Fatalf("%v %v", n, err)
	}
	if _, err := Objects(bytes.NewReader(out), old); err == nil {
		t.Fatal("still open with the old identity")
	}
	tr := tar.NewReader(bytes.NewReader(out))
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	if strings.Join(names, ",") != "a.tar.zst.age,b-20261010T030000Z-1.0.0-r1.pgdump.age" {
		t.Fatalf("order %v", names)
	}
	other, _ := age.GenerateX25519Identity()
	for what, c := range map[string]struct {
		archive []byte
		want    string
	}{
		"another identity": {in, "does not open"},
		"a plain object":   {Archive(t, old.Recipient(), map[string]string{"a.age": "a"}, "b"), "no age file"},
		"cut short":        {in[:len(in)/2], ""},
		"empty":            {Archive(t, old.Recipient(), nil), "no object"},
		"a directory":      {dirArchive(t), "not an object"},
	} {
		ids := []age.Identity{old}
		if what == "another identity" {
			ids = []age.Identity{other}
		}
		if _, err := Reencrypt(bytes.NewReader(c.archive), ids, []age.Recipient{mine.Recipient()}, io.Discard, t.TempDir()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

func dirArchive(t *testing.T) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: "d/", Mode: 0o700, Typeflag: tar.TypeDir})
	tw.Close()
	return b.Bytes()
}

// A set is of format 3 only while a pin of it names a workflow, and holds no cloud or location; both
// formats are read, a later one (a deployment's record has its own) not.
func TestASetsFormatFollowsItsSigners(t *testing.T) {
	t.Parallel()
	const san = "https://github.com/acme/notes/.github/workflows/release.yml@refs/tags/v{v}"
	key := "sha256:" + strings.Repeat("a", 64)
	for signer, format := range map[string]string{key: "2", san: "3"} {
		doc := `{
  "format": ` + format + `,
  "time": "20261204-120000",
  "units": {
    "hub": {
      "product": "alpha",
      "pin": {
        "from": "r.example/p/alpha-installer",
        "version": "1.0.0",
        "revision": 1,
        "channel": "stable",
        "opentofu": "r.example/p/alpha-opentofu@` + key + `",
        "signed_by": "` + signer + `",
        "installers": {
          "box": "r.example/p/alpha-installer@` + key + `"
        }
      },
      "boxes": {
        "box": {
          "object": "hub.box.age",
          "sha256": "ab",
          "release": "1.0.0"
        }
      }
    }
  }
}`
		s, err := Parse("set.json", []byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		s.Format = 0
		if b := s.Marshal(); string(b) != doc {
			t.Errorf("signed by %s, written as:\n%s", signer, b)
		}
		for other, want := range map[string]string{
			"1": "format 1, recorded when releases came from a git repository: this stowage-deploy reads formats 2 and 3 (",
			"4": "format 4, newer than this stowage-deploy's 3: upgrade stowage-deploy",
			"0": "format 0, this stowage-deploy reads formats 2 and 3",
		} {
			bad := strings.Replace(doc, `"format": `+format, `"format": `+other, 1)
			if _, err := Parse("set.json", []byte(bad)); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("format %s: %v", other, err)
			}
		}
	}
}
