package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Every command of docs/operations.md is registered.
func TestEveryDocumentedCommandIsRegistered(t *testing.T) {
	root := newRoot()
	have := map[string]bool{}
	for _, c := range root.Commands() {
		have[c.Name()] = true
	}
	for _, g := range groups {
		for _, name := range g.cmds {
			if !have[name] {
				t.Errorf("%s is in the help, not registered", name)
			}
		}
	}
	for _, name := range []string{"create", "add", "remove", "reconfigure", "credentials", "release", "upgrade", "stop", "start",
		"check", "backup", "restore", "adopt", "list", "show", "logs", "tf", "templates", "bootstrap"} {
		if !have[name] {
			t.Errorf("%s is not registered", name)
		}
	}
}

// The binary knows real clouds alone: the test cloud is registered by test files only. Neither it
// nor the fake provider release is among the binary's packages.
func TestTheBinaryHasNoTestCloud(t *testing.T) {
	for _, n := range provider.Names() {
		if n == "local" {
			t.Fatal("the test cloud is registered in the binary")
		}
	}
	// The go the PATH holds (the toolchain running the tests puts its own first).
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go on the PATH")
	}
	c := exec.Command(gobin, "list", "-deps", ".")
	// Never the network: the module cache and this toolchain alone.
	c.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=readonly")
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.HasSuffix(p, "/internal/provider/localtest") || strings.HasSuffix(p, "/internal/mirror/mirrortest") || p == "testing" {
			t.Errorf("the binary imports %s", p)
		}
	}
}

// The binary has every real cloud registered.
func TestTheBinaryHasItsClouds(t *testing.T) {
	have := map[string]bool{}
	for _, n := range provider.Names() {
		have[n] = true
	}
	for _, n := range []string{"scaleway", "truenas"} {
		if !have[n] {
			t.Errorf("%s is not registered", n)
		}
	}
}

// A command line is read by hand: a product's options pass through, the tool's are taken out, -y
// and -v anywhere.
func TestACommandLineIsReadWithAProductsOptions(t *testing.T) {
	p, err := parseArgs([]string{"acme", "--with", "app", "-t", "big", "--analyzer-key=@k", "--with=x", "-y", "--sources", "a,b", "--all", "--input", "base:URL=http://x/?a=b", "--input=MODE=fast"}, map[string]bool{"all": true}, map[string]string{"t": "template"})
	if err != nil {
		t.Fatal(err)
	}
	if !yes || len(p.pos) != 1 || !p.bools["all"] || strings.Join(p.flags["with"], ",") != "app,x" || p.flags["template"][0] != "big" || p.flags["analyzer-key"][0] != "@k" || strings.Join(p.flags["input"], " ") != "base:URL=http://x/?a=b MODE=fast" {
		t.Fatalf("%+v", p)
	}
	yes = false
	o, err := createOpts(p)
	if err != nil || o.Template != "big" || len(o.With) != 2 || len(o.Options) != 3 {
		t.Fatalf("%+v %v", o, err)
	}
	for _, h := range []string{"-h", "--help"} {
		if _, err := parseArgs([]string{"acme", h}, nil, nil); !errors.Is(err, errHelp) {
			t.Fatalf("%s: %v", h, err)
		}
	}
	if _, err := parseArgs([]string{"--x"}, nil, nil); err == nil {
		t.Fatal("a flag with no value taken")
	}
	for _, f := range []map[string][]string{{"root-dir": {"pkg"}}, {"product": {"alpha"}}} {
		if _, err := createOpts(&args{flags: f}); err == nil || !strings.Contains(err.Error(), "--product P --root-dir D") {
			t.Fatalf("%v: %v", f, err)
		}
	}
	o, err = createOpts(&args{flags: map[string][]string{"root-dir": {"pkg"}, "product": {"alpha"}}})
	if err != nil || o.Dev["alpha"] == nil || !filepath.IsAbs(o.Dev["alpha"].RootDir) || filepath.Base(o.Dev["alpha"].RootDir) != "pkg" {
		t.Fatalf("%+v %v", o.Dev, err)
	}
}

// -h or --help to a command that reads its own flags prints that command's help, and succeeds.
func TestHelpOfACommandThatReadsItsOwnFlags(t *testing.T) {
	for _, args := range [][]string{{"adopt", "--help"}, {"release", "-h"}, {"tf", "--help"}} {
		root := newRoot()
		root.SetArgs(args)
		r, w, err := os.Pipe() // a command's help is printed on standard error
		if err != nil {
			t.Fatal(err)
		}
		stderr := os.Stderr
		os.Stderr = w
		err = run(root)
		os.Stderr = stderr
		w.Close()
		out, _ := io.ReadAll(r)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(string(out), "stowage-deploy "+args[0]) {
			t.Fatalf("%v: %q", args, out)
		}
	}
}

// A command that applies plans, with no terminal and no --yes, is refused before it loads anything
// (here no operator's directory exists: the refusal is the guard's); with --yes it goes on to load.
func TestACommandThatAppliesIsRefusedWithNoOneToConfirm(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("STOWAGE_DEPLOY_HOME", t.TempDir())
	prompting := ui.Prompting
	ui.Prompting = false
	t.Cleanup(func() { ui.Prompting = prompting; yes = false })
	for _, args := range [][]string{{"create", "acme"}, {"add", "acme", "app"}, {"reconfigure", "acme"}, {"credentials", "acme"},
		{"start", "acme"}, {"stop", "acme"}, {"upgrade", "acme"}, {"adopt", "acme"}} {
		yes = false
		root := newRoot()
		root.SetArgs(args)
		root.SetOut(io.Discard)
		if err := run(root); err == nil || !strings.Contains(err.Error(), "no terminal to confirm its plans on: give --yes") {
			t.Errorf("%v: %v", args, err)
		}
		root = newRoot()
		root.SetArgs(append([]string{"--yes"}, args...))
		root.SetOut(io.Discard)
		if err := run(root); err == nil || strings.Contains(err.Error(), "no terminal") {
			t.Errorf("%v --yes: %v (want the load's refusal: no .env)", args, err)
		}
	}
}
