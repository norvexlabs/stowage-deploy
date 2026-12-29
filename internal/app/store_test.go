package app

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/backend"
	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/store/storetest"
	"github.com/norvexlabs/stowage-deploy/internal/unit"
)

// clouds is each real cloud's own keys, complete.
var clouds = map[string]env.Values{
	"scaleway": {"SCW_ACCESS_KEY": "CLOUD-AK", "SCW_SECRET_KEY": "CLOUD-SK", "SCW_DEFAULT_PROJECT_ID": "p", "DISK_BUCKET": "disks"},
	"truenas": {"TRUENAS_ENDPOINT": "wss://192.0.2.1/api/current", "TRUENAS_API_KEY": "1-key", "TRUENAS_POOL": "fast", "TRUENAS_PARENT_DATASET": "vms",
		"TRUENAS_ATTACH": "br0", "TRUENAS_GATEWAY": "192.0.2.254", "TRUENAS_DNS": "192.0.2.53"},
	"vsphere": {"VSPHERE_SERVER": "vc.example.com", "VSPHERE_USER": "deploy", "VSPHERE_PASSWORD": "pw", "VSPHERE_DATACENTER": "dc1", "VSPHERE_ESXI_HOST": "esx1",
		"VSPHERE_DATASTORE": "ds1", "VSPHERE_NETWORK": "VM Network", "VSPHERE_GATEWAY": "192.0.2.254", "VSPHERE_DNS": "192.0.2.53"},
}

// theStore is the state store's own keys, at endpoint.
func theStore(endpoint string) env.Values {
	return env.Values{"STATE_S3_ENDPOINT": endpoint, "STATE_BUCKET": "states", "STATE_ACCESS_KEY": "STORE-AK", "STATE_SECRET_KEY": "STORE-SK"}
}

// testStore is srv's own keys.
func testStore(srv *storetest.S3) env.Values {
	v := theStore(srv.URL)
	v["STATE_S3_REGION"] = storetest.Region
	return v
}

// dotenv is an .env holding each of vals.
func dotenv(vals ...env.Values) string {
	var b strings.Builder
	for _, v := range vals {
		for _, k := range slices.Sorted(maps.Keys(v)) {
			fmt.Fprintf(&b, "%s=%s\n", k, v[k])
		}
	}
	return b.String()
}

// Every cloud's .env names the store by the same keys: complete, the cloud and the store open each
// by its own; each key missing is refused by name, all of them at once and a cloud's beside them;
// with STATE_STORE=local none is needed, and OpenTofu gets none.
func TestEveryCloudsEnvNamesTheSameStore(t *testing.T) {
	t.Parallel()
	for cloud, own := range clouds {
		home := t.TempDir()
		base := env.Values{"PROVIDER": cloud, "STATE_PASSPHRASE": "correct-horse-battery-staple-0123"}
		at := func(vals ...env.Values) (*App, error) {
			writeFile(t, filepath.Join(home, ".env"), dotenv(append([]env.Values{base}, vals...)...))
			return Load(home, filepath.Join(home, ".cache"))
		}
		s3 := theStore("https://store.example")
		a, err := at(own, s3)
		if err != nil {
			t.Errorf("%s: %v", cloud, err)
			continue
		}
		if a.Provider != cloud || a.Backend.Local() || a.Store != a.Backend.Objects() || a.Store.Describe() != "s3://states (store.example)" {
			t.Errorf("%s: %s on %s", cloud, a.Provider, a.Store.Describe())
		}
		for _, k := range backend.Required {
			less := maps.Clone(s3)
			delete(less, k)
			if _, err := at(own, less); err == nil || !strings.Contains(err.Error(), ".env lacks "+k+" (") {
				t.Errorf("%s without %s: %v", cloud, k, err)
			}
		}
		// An .env that names a bucket alone, as one whose store was the cloud's did.
		if _, err := at(own, env.Values{"STATE_BUCKET": "states"}); err == nil || !strings.Contains(err.Error(), ".env lacks STATE_ACCESS_KEY STATE_S3_ENDPOINT STATE_SECRET_KEY (") {
			t.Errorf("%s with STATE_BUCKET alone: %v", cloud, err)
		}
		// The cloud's alone missing: a command that needs none runs, one that needs them names each.
		if a, err := at(s3); err != nil {
			t.Errorf("%s without the cloud's keys: %v", cloud, err)
		} else if _, err := a.cloud(cloud); err == nil || !strings.HasPrefix(err.Error(), ".env lacks ") || !strings.HasSuffix(err.Error(), " (PROVIDER="+cloud+")") {
			t.Errorf("%s without its keys, opened: %v", cloud, err)
		}
		// The tool's, the cloud's and the store's missing: all of them at once, before any wrong value.
		first := slices.Sorted(maps.Keys(own))[0]
		less := maps.Clone(own)
		delete(less, first)
		writeFile(t, filepath.Join(home, ".env"), dotenv(env.Values{"PROVIDER": cloud, "SSH_KEY_FILE": "/elsewhere/id", "SSH_SOURCES": "wrong"}, less))
		_, err = Load(home, filepath.Join(home, ".cache"))
		for _, want := range []string{".env lacks STATE_PASSPHRASE", ".env lacks " + first + " (PROVIDER=" + cloud + ")", ".env lacks STATE_ACCESS_KEY STATE_BUCKET STATE_S3_ENDPOINT STATE_SECRET_KEY (", "STATE_S3_REGION beside them"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: missing keys of all three: %v, want %q", cloud, err, want)
			}
		}
		a, err = at(own, env.Values{"STATE_STORE": "local"})
		if err != nil {
			t.Errorf("%s: STATE_STORE=local: %v", cloud, err)
			continue
		}
		if _, err := a.cloud(cloud); err != nil || len(a.cloudSecrets()) == 0 {
			t.Errorf("%s: its keys: %v", cloud, err)
		}
		if !a.Backend.Local() || a.Store.Describe() != "dir://"+filepath.Join(home, ".state") || strings.Contains(strings.Join(slices.Concat(a.cloudSecrets(), a.Backend.TFEnv()), " "), "AWS_") {
			t.Errorf("%s: local: %s", cloud, a.Store.Describe())
		}
	}
}

// onS3 has the operator directory home, before anything is made, name an S3-compatible store.
func onS3(t *testing.T, home string) *storetest.S3 {
	t.Helper()
	srv := storetest.NewS3(t, "states", "STORE-AK", "STORE-SK")
	path := filepath.Join(home, ".env")
	kept := regexp.MustCompile(`(?m)^STATE_(STORE|DIR)=.*\n`).ReplaceAllString(mustRead(t, path), "")
	writeFile(t, path, kept+dotenv(testStore(srv)))
	return srv
}

// A deployment on the test cloud with its store an S3-compatible bucket, through OpenTofu: every
// state, record and sealed file is in the bucket, asked for by the store's key alone, no root's
// backend overridden; bootstrap makes the directory again from the store's keys and the age
// identity, with no PROVIDER and no cloud's key; the remove leaves the operator's files alone.
func TestADeploymentRunsOnAStoreApartFromItsCloud(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	srv := onS3(t, fl.home)
	s3 := load(t, fl.home, fl.rel)
	fl.a.Env, fl.a.Backend, fl.a.Store = s3.Env, s3.Backend, s3.Store
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	l := fl.a.Layout
	want := []string{l.Deployment("acme"), l.State("acme", "base"), l.OperatorFiles(), l.BackupIdentity(), l.BackupRecipient(), l.SealedFor()}
	slices.Sort(want)
	if got := srv.Keys(); !slices.Equal(got, want) {
		t.Errorf("the bucket holds %q, want %q", got, want)
	}
	for _, o := range fl.units {
		if _, err := os.Stat(filepath.Join(o.Root, unit.OverrideFile)); err == nil {
			t.Errorf("%s: its backend overridden", o.Name())
		}
	}
	if out := fl.outputs("acme", model.Ref{Unit: "base"}); out["boxes"] == nil {
		t.Errorf("read back: %v", out)
	}
	fresh := t.TempDir()
	v := testStore(srv)
	v["AGE_IDENTITY_FILE"] = fl.a.Env.Get("AGE_IDENTITY_FILE")
	if err := Bootstrap(ctx, fresh, t.TempDir(), v); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, filepath.Join(fresh, ".env")); got != mustRead(t, filepath.Join(fl.home, ".env")) {
		t.Errorf("bootstrapped .env\n%s", got)
	}
	for _, c := range Doctor(ctx, fl.home, fl.a.Cache, func(string, string) (*App, error) { return fl.a, nil }, DoctorOpts{}) {
		if c.Name == "store" && (c.Err != nil || !strings.HasPrefix(c.Detail, "s3://states (127.0.0.1:")) {
			t.Errorf("doctor's store check: %+v", c)
		}
	}
	if err := fl.a.Remove(ctx, "acme", "", ""); err != nil {
		t.Fatal(err)
	}
	for _, k := range srv.Keys() {
		if strings.HasPrefix(k, l.Prefix+"/acme/") {
			t.Errorf("left after the remove: %s", k)
		}
	}
	if r := srv.Refused(); len(r) != 0 {
		t.Errorf("requests not the store's key's: %q", r)
	}
}

// bootstrap without the store's keys is refused naming them, whatever cloud's keys the environment
// holds, and writes nothing; a STATE_PREFIX no .env may hold is refused as Load refuses it.
func TestBootstrapIsRefusedWithoutTheStoresKeys(t *testing.T) {
	t.Parallel()
	cloud := maps.Clone(clouds["scaleway"])
	cloud["PROVIDER"] = "scaleway"
	partial := maps.Clone(cloud)
	partial["STATE_BUCKET"] = "states"
	prefix := theStore("https://store.example")
	prefix["STATE_PREFIX"] = "/x"
	for name, c := range map[string]struct {
		v    env.Values
		want string
	}{
		"nothing":          {env.Values{}, "the environment lacks STATE_ACCESS_KEY STATE_BUCKET STATE_S3_ENDPOINT STATE_SECRET_KEY:"},
		"a cloud's alone":  {cloud, "the environment lacks STATE_ACCESS_KEY STATE_BUCKET STATE_S3_ENDPOINT STATE_SECRET_KEY:"},
		"the bucket alone": {partial, "the environment lacks STATE_ACCESS_KEY STATE_S3_ENDPOINT STATE_SECRET_KEY: bootstrap has no .env yet and reads the state store's keys there (STATE_S3_REGION beside them, the region the endpoint is of: unset, it is us-east-1; or STATE_STORE=local"},
		"a wrong prefix":   {prefix, `STATE_PREFIX "/x"`},
	} {
		home := t.TempDir()
		err := Bootstrap(context.Background(), home, t.TempDir(), c.v)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), ".env lacks") {
			t.Errorf("%s: %v", name, err)
		}
		if e, _ := os.ReadDir(home); len(e) != 0 {
			t.Errorf("%s: written: %v", name, e)
		}
	}
}

// doctor names the store's keys an .env lacks, beside its cloud's, under its .env check.
func TestDoctorNamesTheStoresMissingKeys(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".env"), dotenv(env.Values{"PROVIDER": "scaleway", "STATE_PASSPHRASE": "correct-horse-battery-staple-0123", "STATE_BUCKET": "states"}, clouds["scaleway"]))
	var err error
	for _, c := range Doctor(context.Background(), home, filepath.Join(home, ".cache"), nil, DoctorOpts{}) {
		if c.Name == ".env" {
			err = c.Err
		}
		if c.Name == "store" {
			t.Errorf("a store checked with no key: %+v", c)
		}
	}
	if err == nil || !strings.Contains(err.Error(), ".env lacks STATE_ACCESS_KEY STATE_S3_ENDPOINT STATE_SECRET_KEY") {
		t.Errorf("%v", err)
	}
}

// init's .env names every key once, whatever the cloud: the store's, one section for all, and no
// other than those a run requires marked required; filled, it opens.
func TestInitsEnvListsEachStoreKeyOnce(t *testing.T) {
	t.Parallel()
	key := regexp.MustCompile(`(?m)^(?:# )?([A-Z][A-Z0-9_]*)=(.*)$`)
	need := regexp.MustCompile(`(?m)^# required: .*\n([A-Z0-9_]+)=`)
	for cloud, own := range clouds {
		e := initEnv([]string{cloud}, env.Values{}, &model.Descriptor{Product: "alpha"})
		count := map[string]int{}
		for _, m := range key.FindAllSubmatch(e, -1) {
			count[string(m[1])]++
		}
		for _, k := range append([]string{"STATE_STORE", "STATE_S3_REGION", "STATE_LOCK", "STATE_PREFIX"}, backend.Required...) {
			if count[k] != 1 {
				t.Errorf("%s: %s listed %d times", cloud, k, count[k])
			}
		}
		for k, n := range count {
			if n != 1 {
				t.Errorf("%s: %s listed %d times", cloud, k, n)
			}
		}
		if n := bytes.Count(e, []byte("# --- the state store ---\n")); n != 1 {
			t.Errorf("%s: %d store sections", cloud, n)
		}
		p, err := provider.For(func() env.Values { v := maps.Clone(own); v["PROVIDER"] = cloud; return v }())
		if err != nil {
			t.Fatal(err)
		}
		required := slices.Concat(p.RequiredEnv(), backend.Required, []string{"STATE_PASSPHRASE", "SSH_SOURCES", "PUBLIC_ADDRESS"})
		slices.Sort(required)
		var marked []string
		for _, m := range need.FindAllSubmatch(e, -1) {
			marked = append(marked, string(m[1]))
		}
		slices.Sort(marked)
		if !slices.Equal(marked, required) {
			t.Errorf("%s: marked required %q, a run requires %q", cloud, marked, required)
		}
		fill := env.Values{"STATE_PASSPHRASE": "correct-horse-battery-staple-0123", "SSH_SOURCES": "192.0.2.0/24"}
		maps.Copy(fill, own)
		maps.Copy(fill, theStore("https://store.example"))
		filled := key.ReplaceAllFunc(e, func(l []byte) []byte {
			k, _, _ := strings.Cut(string(l), "=")
			if v, ok := fill[k]; ok {
				return []byte(k + "=" + v)
			}
			return l
		})
		home := t.TempDir()
		writeFile(t, filepath.Join(home, ".env"), string(filled))
		if a, err := Load(home, filepath.Join(home, ".cache")); err != nil || a.Provider != cloud || a.Backend.Local() {
			t.Errorf("%s: the .env filled: %v", cloud, err)
		}
	}
}

// A STATE_PREFIX is a key prefix: no space, no empty component, none that a store on this machine
// would take for another directory.
func TestAStatePrefixIsAKeyPrefix(t *testing.T) {
	t.Parallel()
	for prefix, ok := range map[string]bool{"": true, "sd": true, "team/sd": true, "team/.sd": true, "a..b": true,
		"a b": false, "team/a b": false, "/x": false, "x/": false, "/": false, "a//b": false, ".": false, "..": false, "../x": false, "a/../x": false, "a/.": false} {
		l, err := layoutOf(env.Values{"STATE_PREFIX": prefix})
		if (err == nil) != ok || (!ok && !strings.Contains(err.Error(), fmt.Sprintf("STATE_PREFIX %q", prefix))) {
			t.Errorf("%q: %v", prefix, err)
		}
		if want := prefix; ok && want != "" && l.Prefix != want || prefix == "" && l.Prefix != DefaultPrefix {
			t.Errorf("%q: %q", prefix, l.Prefix)
		}
	}
}

// bootstrap reads a store on this machine where STATE_DIR says: the operator's directory's .state
// when unset, a relative one in it, a quoted ~/ under the home directory, as the identity's; with
// no sealed files there, it names the store it read. A ~/ with no home directory is refused.
func TestBootstrapReadsTheStoreStateDirNames(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.a.SealOperator(ctx); err != nil {
		t.Fatal(err)
	}
	from, identity := os.DirFS(fl.a.Env.Get("STATE_DIR")), mustRead(t, fl.a.Env.Get("AGE_IDENTITY_FILE"))
	for name, c := range map[string]struct{ dir, at string }{
		"unset":    {"", "home/.state"},
		"relative": {"kept/st", "home/kept/st"},
		"~/":       {"~/st", "user/st"},
	} {
		tmp := t.TempDir()
		home, user := filepath.Join(tmp, "home"), filepath.Join(tmp, "user")
		writeFile(t, filepath.Join(user, "keys.txt"), identity)
		v := env.Values{"STATE_STORE": "local", "STATE_DIR": c.dir, "AGE_IDENTITY_FILE": "~/keys.txt"}
		if err := Bootstrap(ctx, home, user, v); err == nil || !strings.Contains(err.Error(), "not in the store read, dir://"+filepath.Join(tmp, c.at)+" ") {
			t.Errorf("%s, no store there: %v", name, err)
		}
		if err := os.CopyFS(filepath.Join(tmp, c.at), from); err != nil {
			t.Fatal(err)
		}
		if err := Bootstrap(ctx, home, user, v); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if mustRead(t, filepath.Join(home, ".env")) != mustRead(t, filepath.Join(fl.home, ".env")) || v["STATE_DIR"] != c.dir {
			t.Errorf("%s: the .env written is not the sealed one, or the keys given changed: %v", name, v)
		}
	}
}
