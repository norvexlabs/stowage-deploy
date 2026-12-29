package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/norvexlabs/stowage-deploy/internal/provider"
	"github.com/norvexlabs/stowage-deploy/internal/tofu"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Every command of docs/operations.md is registered.
func TestEveryDocumentedCommandIsRegistered(t *testing.T) {
	root := newRoot()
	have := map[string]bool{}
	for _, c := range root.Commands() {
		have[c.Name()] = true
	}
	helped := map[string]bool{}
	for _, g := range groups {
		for _, name := range g.cmds {
			helped[name] = true
			if !have[name] {
				t.Errorf("%s is in the help, not registered", name)
			}
		}
	}
	for name := range have {
		if !helped[name] {
			t.Errorf("%s is registered, not in the help", name)
		}
	}
	for _, name := range []string{"create", "add", "remove", "reconfigure", "credentials", "init", "doctor", "releases", "changelog", "pin", "upgrade", "stop", "start",
		"check", "backup", "restore", "adopt", "list", "show", "logs", "tf", "ssh", "templates", "bootstrap"} {
		if !have[name] {
			t.Errorf("%s is not registered", name)
		}
	}
}

// The binary knows real clouds alone: the test cloud is registered by test files only. Neither it
// nor the fake provider release is among the binary's packages.
func TestTheBinaryHasNoTestCloud(t *testing.T) {
	for _, n := range provider.Names() {
		if n == "local" || n == "far" {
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
		if strings.HasSuffix(p, "/internal/provider/localtest") || strings.HasSuffix(p, "/internal/provider/fartest") || strings.HasSuffix(p, "/internal/mirror/mirrortest") || strings.HasSuffix(p, "/internal/store/storetest") || p == "testing" {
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
	for _, n := range []string{"scaleway", "truenas", "vsphere"} {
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

// create's --unrecorded is for a set's backups: refused without --from-set, before anything loads.
func TestCreatesUnrecordedGoesWithASet(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("STOWAGE_DEPLOY_HOME", t.TempDir())
	t.Cleanup(func() { yes = false })
	for args, refused := range map[string]bool{"create acme --unrecorded --yes": true, "create acme --from-set 20261204-120000 --unrecorded --yes": false} {
		root := newRoot()
		root.SetArgs(strings.Fields(args))
		root.SetOut(io.Discard)
		if err := run(root); err == nil || strings.Contains(err.Error(), "--unrecorded goes with --from-set") != refused {
			t.Errorf("%s: %v", args, err)
		}
	}
}

// -h or --help to a command that reads its own flags prints that command's help, and succeeds.
func TestHelpOfACommandThatReadsItsOwnFlags(t *testing.T) {
	for _, args := range [][]string{{"adopt", "--help"}, {"pin", "-h"}, {"tf", "--help"}, {"ssh", "-h"}} {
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

// ssh's command line: the slug, the box or none, the remote command's words after -- untouched (its
// flags too); -y and -v before the slug taken, as tf takes them, and refused after it; -h anywhere
// before -- is the help; anything else refused with the usage.
func TestSSHsCommandLine(t *testing.T) {
	for in, want := range map[string]string{
		"acme":                               "acme||",
		"-v acme base/hub":                   "acme|base/hub|",
		"acme -- journalctl -u x --since 1h": "acme||journalctl -u x --since 1h",
		"acme base/hub -- -- ls":             "acme|base/hub|-- ls",
	} {
		slug, box, cmd, err := sshArgs(strings.Fields(in))
		if got := slug + "|" + box + "|" + strings.Join(cmd, " "); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"":                          "usage: stowage-deploy ssh",
		"acme a b":                  "usage: stowage-deploy ssh",
		"acme --":                   "nothing after --",
		"acme -t":                   "-t: a command's words go after --",
		"--x acme":                  "--x: no such flag",
		"acme base/hub ls -l":       "usage: stowage-deploy ssh",
		"acme -v":                   "-v goes before the slug",
		"acme base/hub --yes -- ls": "--yes goes before the slug",
	} {
		if _, _, _, err := sshArgs(strings.Fields(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
	t.Cleanup(func() { yes, verbose, tofu.Verbose = false, false, false })
	yes, verbose, tofu.Verbose = false, false, false
	if _, _, _, err := sshArgs([]string{"-y", "--verbose", "acme"}); err != nil || !yes || !verbose || !tofu.Verbose {
		t.Fatalf("-y -v not taken: %v %v %v %v", err, yes, verbose, tofu.Verbose)
	}
	for _, in := range []string{"--help", "acme -h", "acme base/hub --help -- ls"} {
		if _, _, _, err := sshArgs(strings.Fields(in)); !errors.Is(err, errHelp) {
			t.Fatalf("%q: %v", in, err)
		}
	}
	if _, _, cmd, err := sshArgs(strings.Fields("acme -- ls --help")); err != nil || strings.Join(cmd, " ") != "ls --help" {
		t.Fatalf("a command's --help taken: %q %v", cmd, err)
	}
}

// A remote command's exit status other than 0 is the process's; any other error is 1, an interrupt
// 130.
func TestARemoteStatusIsTheProcesss(t *testing.T) {
	for err, want := range map[error]int{fmt.Errorf("x: %w", exitStatus(7)): 7, exitStatus(255): 255, errors.New("refused"): 1, ui.ErrInterrupted: 130} {
		if got := exit(err); got != want {
			t.Errorf("%v: %d, want %d", err, got, want)
		}
	}
}

// The operator's directory and its cache given as ~/…, quoted in the shell, are the home
// directory's, as in .env.
func TestTheDirectoriesTheShellNamesTakeATilde(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("STOWAGE_DEPLOY_HOME", "~/ops")
	t.Setenv("STOWAGE_DEPLOY_CACHE", "~/cache")
	if h := home(); h != filepath.Join(user, "ops") {
		t.Error(h)
	}
	if c := cache("/x"); c != filepath.Join(user, "cache") {
		t.Error(c)
	}
	// A relative one is the working directory's, given absolute: OpenTofu runs elsewhere.
	t.Chdir(user)
	t.Setenv("STOWAGE_DEPLOY_HOME", ".")
	t.Setenv("STOWAGE_DEPLOY_CACHE", "c")
	if h, c := home(), cache("/x"); h != user || c != filepath.Join(user, "c") {
		t.Error(h, c)
	}
}

// rekey, recipients and backup need no cloud's key: with none in .env each gets as far as its own refusal.
func TestNoCloudsKeyIsNeededForTheStoreOrTheBoxes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("STOWAGE_DEPLOY_HOME", dir)
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("PROVIDER=scaleway\nSTATE_STORE=local\nSTATE_PASSPHRASE=correct-horse-battery-staple-0123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{"rekey --all": "STATE_PASSPHRASE_OLD is not set", "recipients": "AGE_RECIPIENTS names no one", "backup --all": "no deployment"} {
		root := newRoot()
		root.SetArgs(strings.Fields(args))
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
}
