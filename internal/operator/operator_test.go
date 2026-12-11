package operator

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/armor"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

func keys(t *testing.T) (*Keys, *age.X25519Identity) {
	t.Helper()
	op, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: op.Recipient().String()}, op
}

func writeFile(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Two first backups racing (two creates on a fresh store) make one backup identity between them:
// its private key created conditionally, the loser reading the winner's public key.
func TestTheBackupIdentityIsMadeOnceWhenTwoRunsRace(t *testing.T) {
	k, _ := keys(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	got := make([]string, 8)
	errs := make([]error, 8)
	for i := range got {
		wg.Add(1)
		go func(i int) { defer wg.Done(); got[i], errs[i] = k.BackupRecipient(ctx) }(i)
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil || got[i] != got[0] {
			t.Fatalf("run %d: %q %v (run 0: %q)", i, got[i], errs[i], got[0])
		}
	}
}

// A restore opens the identity the backups were made with, and never makes one: none stored, it
// refuses before anything is written.
func TestARestoreNeverMakesABackupIdentity(t *testing.T) {
	k, op := keys(t)
	ctx := context.Background()
	if _, err := k.BackupIdentity(ctx); err == nil || !strings.Contains(err.Error(), "no backup identity") {
		t.Fatalf("got %v", err)
	}
	if got, _ := k.Store.List(ctx, ""); len(got) != 0 {
		t.Fatalf("a restore wrote %v", got)
	}
	r, err := k.BackupRecipient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "keys.txt")
	writeFile(t, f, op.String()+"\n")
	k.IdentityFile = f
	id, err := k.BackupIdentity(ctx)
	if err != nil || id.Public != r {
		t.Fatalf("opened %v %v, want the identity of %s", id, err, r)
	}
}

func TestOnlyAnAgeFileIsTakenForAnExport(t *testing.T) {
	for in, ok := range map[string]bool{
		"age-encryption.org/v1\n-> X25519 x\n": true, "-----BEGIN AGE ENCRYPTED FILE-----\nYWdl\n": true,
		"": false, "project: p\nsecrets: {}\n": false, "age-encryption.org/v2\n": false,
	} {
		if IsAge([]byte(in)) != ok {
			t.Errorf("%q", in)
		}
	}
}

func TestAnArmoredExportOpensAsABinaryOneDoes(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	var bin, arm bytes.Buffer
	w, _ := age.Encrypt(&bin, id.Recipient())
	w.Write([]byte("ADMIN_PASS=x\n"))
	w.Close()
	a := armor.NewWriter(&arm)
	w, _ = age.Encrypt(a, id.Recipient())
	w.Write([]byte("ADMIN_PASS=x\n"))
	w.Close()
	a.Close()
	for name, data := range map[string][]byte{"binary": bin.Bytes(), "armored": arm.Bytes()} {
		if !IsAge(data) {
			t.Fatalf("%s: not taken for an age file", name)
		}
		got, err := Open(data, []age.Identity{id})
		if err != nil || string(got) != "ADMIN_PASS=x\n" {
			t.Fatalf("%s: %q, %v", name, got, err)
		}
	}
}

// The root's backup setting: kept on the box, encrypted to the backup identity first, then every
// operator's key — never a destination, so no box holds a storage credential.
func TestTheBackupsAreKeptOnTheBoxForTheBackupIdentityAndTheOperators(t *testing.T) {
	k, op := keys(t)
	other, _ := age.GenerateX25519Identity()
	k.Recipients = op.Recipient().String() + ", " + other.Recipient().String()
	ctx := context.Background()
	b, err := k.BackupSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bid, _ := k.BackupRecipient(ctx)
	want := map[string]any{"keep_local": KeepLocal, "recipients": []string{bid, op.Recipient().String(), other.Recipient().String()}}
	if !reflect.DeepEqual(b, want) {
		t.Fatalf("got %v, want %v", b, want)
	}
}

const testDotenv = "STATE_BUCKET=st\nPRODUCT_CERT=secrets/vendor.p12\nSSH_KEY_FILE=~/.ssh/id_ed25519\n"

// operatorNames is what an operator seals: .env, a stack, a pin, the files .env names (in the
// directory and the home directory), a per-deployment option file.
var operatorNames = []string{"stacks/pair.yaml", "pins/alpha.env", "secrets/vendor.p12", "secrets/acme.key", "~/.ssh/id_ed25519", "~/.ssh/id_ed25519.pub"}

// sealedOperator writes an operator's files in a directory and a home, and seals them.
func sealedOperator(t *testing.T) (*Files, map[string]string, string) {
	t.Helper()
	k, op := keys(t)
	f := &Files{Dir: t.TempDir(), UserHome: t.TempDir(), Keys: k}
	files := map[string]string{
		".env": testDotenv, "secrets/vendor.p12": "p12", "secrets/acme.key": "key-acme", "stacks/pair.yaml": "format: 1\n",
		"pins/alpha.env": "PRODUCT=alpha\n", "~/.ssh/id_ed25519": "private", "~/.ssh/id_ed25519.pub": "public",
	}
	for name, s := range files {
		p, err := pathOf(f.Dir, f.UserHome, name)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, p, s)
	}
	writeFile(t, filepath.Join(f.Dir, "secrets", "not-mine.txt"), "x")
	if err := f.Seal(context.Background(), operatorNames, []string{"secrets/{slug}.key"}); err != nil {
		t.Fatal(err)
	}
	idf := filepath.Join(t.TempDir(), "keys.txt")
	writeFile(t, idf, op.String()+"\n")
	return f, files, idf
}

// newMachine is an empty directory and home reading f's store with the identity in idf.
func newMachine(t *testing.T, f *Files, idf string) *Files {
	t.Helper()
	k := *f.Keys
	k.IdentityFile = idf
	return &Files{Dir: t.TempDir(), UserHome: t.TempDir(), Keys: &k}
}

// An operator machine lost is made again from the store and the identity alone: every file the
// manifest lists — .env, the stacks, the pins, the files .env names in the directory and the home
// directory, the option files — is written back where it was, on a new machine that holds no
// descriptor and no pin.
func TestTheOperatorsFilesComeBackFromTheirManifestAlone(t *testing.T) {
	f, files, idf := sealedOperator(t)
	ctx := context.Background()
	if sealed, _ := f.Keys.Store.Get(ctx, f.Keys.Layout.OperatorFiles()); strings.Contains(string(sealed), "key-acme") {
		t.Fatal("stored in clear")
	}
	b := newMachine(t, f, idf)
	if err := b.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	for name, s := range files {
		p, _ := pathOf(b.Dir, b.UserHome, name)
		got, err := os.ReadFile(p)
		if err != nil || string(got) != s {
			t.Fatalf("%s: %q %v, want %q", p, got, err, s)
		}
		if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: mode %v", p, st.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(b.Dir, "secrets", "not-mine.txt")); err == nil {
		t.Fatal("a file not named was sealed")
	}
	v, err := env.Read(filepath.Join(b.Dir, ".env"))
	if err != nil || v["PRODUCT_CERT"] != "secrets/vendor.p12" {
		t.Fatalf("%v %v", v, err)
	}
	// Again: the same bytes are kept; one different refuses the whole bootstrap, nothing written.
	if err := b.Bootstrap(ctx); err != nil {
		t.Fatalf("a second bootstrap: %v", err)
	}
	writeFile(t, filepath.Join(b.Dir, ".env"), "mine\n")
	os.Remove(filepath.Join(b.Dir, "secrets", "acme.key"))
	if err := b.Bootstrap(ctx); err == nil || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("a different .env: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b.Dir, "secrets", "acme.key")); err == nil {
		t.Fatal("written beside a refusal")
	}
}

// An archive is sealed for public recipients, not signed: what it holds is never taken on its word.
// An entry the manifest leaves out; a file of the home directory the sealed .env does not name (an
// authorized_keys, an autostart entry); in the operator's directory, anything but .env, a stack, a
// pin, a file .env names, an option's operator file (the cache, a dot-directory, a script), even
// listed; a manifest naming a file not there; no manifest, no .env — each refuses it whole, nothing
// written.
func TestAnArchiveWritesOnlyWhatStowageDeploySeals(t *testing.T) {
	f, _, idf := sealedOperator(t)
	to, _, err := f.Keys.recipients()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	man := func(names ...string) string {
		b, _ := json.Marshal(map[string]any{"format": 1, "files": names, "patterns": []string{"secrets/{slug}.key"}})
		return string(b)
	}
	for name, entries := range map[string]map[string]string{
		"unlisted":            {ManifestName: man(".env"), ".env": testDotenv, "stacks/x.yaml": "x"},
		"home, unnamed":       {ManifestName: man(".env", "~/.ssh/authorized_keys"), ".env": testDotenv, "~/.ssh/authorized_keys": "ssh-ed25519 AAAA attacker"},
		"autostart":           {ManifestName: man(".env", "~/.config/autostart/x.desktop"), ".env": testDotenv, "~/.config/autostart/x.desktop": "[Desktop Entry]"},
		"leaves":              {ManifestName: man(".env", "../x"), ".env": testDotenv, "../x": "x"},
		"missing":             {ManifestName: man(".env", "pins/a.env"), ".env": testDotenv},
		"no manifest":         {".env": testDotenv},
		"no .env":             {ManifestName: man("pins/a.env"), "pins/a.env": "x"},
		"the cache":           {ManifestName: man(".env", ".cache/tofu/cli.tfrc"), ".env": testDotenv, ".cache/tofu/cli.tfrc": "x"},
		"a dot-dir":           {ManifestName: man(".env", ".git/hooks/pre-commit"), ".env": testDotenv, ".git/hooks/pre-commit": "x"},
		"anything":            {ManifestName: man(".env", "tools/run.sh"), ".env": testDotenv, "tools/run.sh": "x"},
		"not a pin":           {ManifestName: man(".env", "pins/x.sh"), ".env": testDotenv, "pins/x.sh": "x"},
		"named, in a dot-dir": {ManifestName: man(".env", ".cache/tofu/cli.tfrc"), ".env": testDotenv + "TOFU_RC=.cache/tofu/cli.tfrc\n", ".cache/tofu/cli.tfrc": "x"},
		"a pattern out":       {ManifestName: `{"format":1,"files":[".env","x/a.key"],"patterns":["../{slug}.key"]}`, ".env": testDotenv, "x/a.key": "x"},
	} {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		for n, s := range entries {
			tw.WriteHeader(&tar.Header{Name: n, Mode: 0o600, Size: int64(len(s)), Typeflag: tar.TypeReg})
			tw.Write([]byte(s))
		}
		tw.Close()
		sealed, err := Seal(b.Bytes(), to)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Keys.Store.Put(ctx, f.Keys.Layout.OperatorFiles(), sealed); err != nil {
			t.Fatal(err)
		}
		m := newMachine(t, f, idf)
		if err := m.Bootstrap(ctx); err == nil {
			t.Fatalf("%s: bootstrapped", name)
		}
		for _, d := range []string{m.Dir, m.UserHome} {
			if got, _ := filepath.Glob(filepath.Join(d, "*")); len(got) > 0 {
				t.Fatalf("%s: wrote %v", name, got)
			}
			if got, _ := filepath.Glob(filepath.Join(d, ".*")); len(got) > 0 {
				t.Fatalf("%s: wrote %v", name, got)
			}
		}
	}
}

// A file is named relative to the directory or under the home directory, both ways; an absolute
// path (another machine has none) and a path leaving them are refused.
func TestAnOperatorFileIsNamedInsideTheDirectoryOrTheHome(t *testing.T) {
	dir, user := "/w/ops", "/home/op"
	for v, want := range map[string]string{".env": "/w/ops/.env", "~/.ssh/k": "/home/op/.ssh/k", "secrets/./a": "/w/ops/secrets/a"} {
		name, err := FileName(v)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if p, err := pathOf(dir, user, name); err != nil || p != want {
			t.Fatalf("%s: %q %v", v, p, err)
		}
	}
	for _, v := range []string{"/etc/passwd", "../x", "~/../x", "secrets/../../x"} {
		if n, err := FileName(v); err == nil {
			t.Fatalf("%q named %q", v, n)
		}
		if p, err := pathOf(dir, user, v); err == nil && !strings.HasPrefix(v, "/") {
			t.Fatalf("%q written to %s", v, p)
		}
	}
}

// With no SSH_KEY_FILE in .env, the key the tool takes then (~/.ssh/id_ed25519 and its .pub) is
// sealed and written back.
func TestTheDefaultSSHKeyComesBack(t *testing.T) {
	k, op := keys(t)
	f := &Files{Dir: t.TempDir(), UserHome: t.TempDir(), Keys: k}
	writeFile(t, filepath.Join(f.Dir, ".env"), "STATE_BUCKET=st\n")
	writeFile(t, filepath.Join(f.UserHome, ".ssh", "id_ed25519"), "private")
	writeFile(t, filepath.Join(f.UserHome, ".ssh", "id_ed25519.pub"), "public")
	if err := f.Seal(context.Background(), []string{DefaultSSHKey, DefaultSSHKey + ".pub"}, nil); err != nil {
		t.Fatal(err)
	}
	idf := filepath.Join(t.TempDir(), "keys.txt")
	writeFile(t, idf, op.String()+"\n")
	b := newMachine(t, f, idf)
	if err := b.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(b.UserHome, ".ssh", "id_ed25519.pub")); string(got) != "public" {
		t.Fatalf("%q", got)
	}
}

// A post-quantum operator's key (age1pq1…) makes a post-quantum backup identity: a backup is
// encrypted to both, and age encrypts one file to one kind alone.
func TestPostQuantumOperatorsMakeAPostQuantumBackupIdentity(t *testing.T) {
	t.Parallel()
	op, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: op.Recipient().String()}
	ctx := context.Background()
	to, names, err := k.BackupRecipients(ctx)
	if err != nil || len(to) != 2 || !strings.HasPrefix(names[0], "age1pq1") || names[1] != op.Recipient().String() {
		t.Fatalf("got %v %v", names, err)
	}
	f := filepath.Join(t.TempDir(), "keys.txt")
	writeFile(t, f, op.String()+"\n")
	k.IdentityFile = f
	id, err := k.BackupIdentity(ctx)
	if err != nil || id.Public != names[0] || !strings.HasPrefix(id.Secret, "AGE-SECRET-KEY-PQ-1") {
		t.Fatalf("opened %v %v, want the identity of %s", id, err, names[0])
	}
	sealed, err := Seal([]byte("archive"), to)
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := Open(sealed, []age.Identity{id}); err != nil || string(plain) != "archive" {
		t.Fatalf("the backup identity opens %q %v", plain, err)
	}
}

// Classic and post-quantum keys together are refused, naming the classic ones to replace.
func TestAGERecipientsOfBothKindsAreRefused(t *testing.T) {
	t.Parallel()
	pq, _ := age.GenerateHybridIdentity()
	cl, _ := age.GenerateX25519Identity()
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: pq.Recipient().String() + "," + cl.Recipient().String()}
	_, err := k.Operators()
	if err == nil || !strings.Contains(err.Error(), "cannot encrypt one file together") || !strings.Contains(err.Error(), "replace "+cl.Recipient().String()+" with") {
		t.Fatalf("got %v", err)
	}
	if _, err := k.BackupRecipient(context.Background()); err == nil {
		t.Fatal("a backup identity was made for keys of both kinds")
	}
	if _, err := k.Store.Get(context.Background(), k.Layout.BackupIdentity()); err == nil {
		t.Fatal("a backup identity is in the store")
	}
}

// A store's backup identity keeps the kind it was made with: operators of the other kind are
// refused before anything is encrypted, naming both.
func TestABackupIdentityOfTheOtherKindIsRefused(t *testing.T) {
	t.Parallel()
	k, _ := keys(t)
	ctx := context.Background()
	bid, err := k.BackupRecipient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pq, _ := age.GenerateHybridIdentity()
	k.Recipients = pq.Recipient().String()
	if _, err := k.BackupSettings(ctx); err == nil || !strings.Contains(err.Error(), "the backup identity ("+bid+") is classic (age1…) and AGE_RECIPIENTS post-quantum") {
		t.Fatalf("got %v", err)
	}
}

// Each kind is read back: a classic key and a post-quantum one, and what is neither refused.
func TestParseRecipientReadsBothKinds(t *testing.T) {
	t.Parallel()
	pq, _ := age.GenerateHybridIdentity()
	cl, _ := age.GenerateX25519Identity()
	for _, s := range []string{pq.Recipient().String(), cl.Recipient().String()} {
		r, err := ParseRecipient(s)
		if err != nil || r.(interface{ String() string }).String() != s {
			t.Fatalf("%s: %v %v", s, r, err)
		}
	}
	for _, s := range []string{"", "age1pq1", "age1x", pq.String()} {
		if _, err := ParseRecipient(s); err == nil {
			t.Fatalf("%q was taken", s)
		}
	}
}

// The other way: a post-quantum backup identity refuses classic operators too.
func TestAPostQuantumBackupIdentityRefusesClassicOperators(t *testing.T) {
	t.Parallel()
	op, _ := age.GenerateHybridIdentity()
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: op.Recipient().String()}
	ctx := context.Background()
	bid, err := k.BackupRecipient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cl, _ := age.GenerateX25519Identity()
	k.Recipients = cl.Recipient().String()
	if _, _, err := k.BackupRecipients(ctx); err == nil || !strings.Contains(err.Error(), "the backup identity ("+bid+") is post-quantum (age1pq1…) and AGE_RECIPIENTS classic") {
		t.Fatalf("got %v", err)
	}
}

// A post-quantum identity whose public key was never written beside it (a run cut off between the
// two writes) has it derived from the identity.
func TestAPostQuantumBackupIdentitysPublicKeyIsDerivedWhenMissing(t *testing.T) {
	defer func(w time.Duration) { publicKeyWait = w }(publicKeyWait)
	publicKeyWait = time.Millisecond
	op, _ := age.GenerateHybridIdentity()
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: op.Recipient().String()}
	f := filepath.Join(t.TempDir(), "keys.txt")
	writeFile(t, f, op.String()+"\n")
	k.IdentityFile = f
	ctx := context.Background()
	bid, err := k.BackupRecipient(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Store.Delete(ctx, k.Layout.BackupRecipient()); err != nil {
		t.Fatal(err)
	}
	if got, err := k.BackupRecipient(ctx); err != nil || got != bid {
		t.Fatalf("derived %q %v, want %s", got, err, bid)
	}
}

// AGE_RECIPIENTS takes 15 keys, the box's 16 with the backup identity's, and refuses a 16th.
func TestAGERecipientsTakeFifteenKeys(t *testing.T) {
	t.Parallel()
	var names []string
	for range MaxRecipients {
		id, _ := age.GenerateX25519Identity()
		names = append(names, id.Recipient().String())
	}
	k := &Keys{Store: store.NewMemory(), Layout: store.Layout{Prefix: "p"}, Recipients: strings.Join(names[:MaxRecipients-1], ",")}
	ctx := context.Background()
	if _, names, err := k.BackupRecipients(ctx); err != nil || len(names) != MaxRecipients {
		t.Fatalf("15 keys: %d %v", len(names), err)
	}
	k.Recipients = strings.Join(names, ",")
	if _, err := k.Operators(); err == nil || !strings.Contains(err.Error(), "names 16 keys: at most 15") {
		t.Fatalf("16 keys: %v", err)
	}
}

// A list of classic age keys alone is warned of; none, or one holding a post-quantum key (alone,
// or with classic ones, which recipients refuses), is not.
func TestAClassicListAloneIsWarnedOf(t *testing.T) {
	t.Parallel()
	c1, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	c2, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	p, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	classic, second, pqKey := c1.Recipient().String(), c2.Recipient().String(), p.Recipient().String()
	for _, c := range []struct {
		list string
		warn bool
	}{
		{"", false},
		{classic, true},
		{classic + "," + second, true},
		{pqKey, false},
		{classic + "," + pqKey, false},
		{classic + ",agepq1typo", false},
	} {
		w := ClassicWarning(c.list)
		if (w != "") != c.warn {
			t.Errorf("%q: warned %q, want a warning %v", c.list, w, c.warn)
		}
		if c.warn && !strings.Contains(w, "age-keygen -pq") {
			t.Errorf("%q: the warning names no fix: %s", c.list, w)
		}
	}
}
