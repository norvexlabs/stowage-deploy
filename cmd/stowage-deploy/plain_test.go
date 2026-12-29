package main

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/app"
	"github.com/norvexlabs/stowage-deploy/internal/model"
)

var update = flag.Bool("update", false, "rewrite the plain output's golden files")

// The help's plain text, the top one and a command's, is the golden's byte for byte.
func TestThePlainHelpIsTheGolden(t *testing.T) {
	var all []byte
	for _, args := range [][]string{{"--help"}, {"list", "--help"}, {"pin", "-h"}, {"init", "-h"}} {
		root := newRoot()
		root.SetArgs(args)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr := os.Stderr
		os.Stderr = w
		done := make(chan []byte)
		go func() { b, _ := io.ReadAll(r); done <- b }()
		err = run(root)
		os.Stderr = stderr
		w.Close()
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		all = append(all, <-done...)
	}
	golden(t, "help.golden", string(all))
}

// golden compares got with testdata/name, rewritten under -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("the plain output differs from %s (-update only for a deliberate change):\n%s", path, got)
	}
}

// at is a unit's instance on a cloud, in a location.
func at(cloud, location string) *model.Unit {
	return &model.Unit{Product: "alpha", Instance: &model.Instance{Cloud: cloud, Location: location}}
}

// show's plain text, a deployment in one place and one in several (two clouds; two locations of
// one), is the golden's byte for byte: the clouds' columns are the second's alone.
func TestThePlainShowIsTheGolden(t *testing.T) {
	text := func(units map[string]*model.Unit) string {
		d := &model.Deployment{Slug: "acme", Stack: "pair", Units: units}
		var rows []app.BoxRow
		for _, ref := range d.Refs() {
			i, err := d.Get(ref)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, app.BoxRow{Ref: ref.String(), Cloud: i.Cloud, Location: i.Location, Product: "alpha", Version: "1.2.0", Power: "on", Box: ref.Unit, Made: "made", Address: "192.0.2.10", Names: []string{ref.Unit + ".acme.example"}})
		}
		return showText(d, rows) + "\n"
	}
	golden(t, "show-one.golden", text(map[string]*model.Unit{"hub": at("near", "here"), "app": at("near", "here")}))
	golden(t, "show-several.golden", text(map[string]*model.Unit{"hub": at("near", "here"), "app": at("apart", "yonder")})+
		text(map[string]*model.Unit{"hub": at("near", "here"), "app": at("near", "there")}))
}

// list's plain table, run through the command line on records in a store: a deployment on one cloud
// names its locations alone, one on several each with its cloud.
func TestThePlainListIsTheGolden(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("STOWAGE_DEPLOY_HOME", dir)
	write(t, filepath.Join(dir, ".env"), "PROVIDER=scaleway\nSTATE_STORE=local\nSTATE_PASSPHRASE=correct-horse-battery-staple-0123\n")
	list := func(records map[string]string) string {
		if err := os.RemoveAll(filepath.Join(dir, ".state")); err != nil {
			t.Fatal(err)
		}
		for slug, units := range records {
			write(t, filepath.Join(dir, ".state", "stowage-deploy", slug, "deployment.json"), `{"format": 4, "slug": "`+slug+`", "stack": "pair", "units": {`+units+`}}`)
		}
		out, err := stdoutOf(t, "list")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	unit := func(name, cloud, location string) string {
		return `"` + name + `": {"product": "alpha", "cloud": "` + cloud + `", "location": "` + location + `", "carried": true, "instances": null, "pin": null}`
	}
	one := map[string]string{
		"acme": unit("hub", "scaleway", "nl-ams-1") + "," + unit("app", "scaleway", "nl-ams-1"),
		"beta": unit("hub", "vsphere", "store-1"),
	}
	golden(t, "list-one.golden", list(one))
	one["both"] = unit("hub", "vsphere", "store-1") + "," + unit("app", "scaleway", "nl-ams-1")
	golden(t, "list-several.golden", list(one))
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// stdoutOf runs a command line and gives what it wrote on standard output.
func stdoutOf(t *testing.T, args ...string) (string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdout")
	w, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	root := newRoot()
	root.SetArgs(args)
	err = run(root)
	b, rerr := os.ReadFile(path)
	if rerr != nil {
		t.Fatal(rerr)
	}
	return string(b), err
}
