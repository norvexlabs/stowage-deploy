package tofu

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestASecretNamedVarIsRedactedInTheLog(t *testing.T) {
	got := strings.Join(redact([]string{"plan", "-var", "zone=x", "-var", "registry_pull_password=s3cret", "-var", "api_token=t"}), " ")
	if strings.Contains(got, "s3cret") || strings.Contains(got, "=t") || !strings.Contains(got, "zone=x") {
		t.Fatalf("got %q", got)
	}
}

// A secret is replaced wherever it falls in a log, even split across two writes, the longest
// first; a value too short to be told from an ordinary word is left.
func TestASecretIsRedactedFromTheLogWhateverTheWrites(t *testing.T) {
	var b strings.Builder
	r := NewRedactor(&b, []string{"s3cr3t-value", "s3cr3t", "on"})
	for _, w := range []string{"a s3cr", "3t-value b\nturned on, s3c", "r3t\nlast s3cr3t"} {
		if _, err := r.Write([]byte(w)); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "a (redacted) b\nturned on, (redacted)\nlast (redacted)"
	if b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
	if got := RedactString("x s3cr3t-value y", []string{"s3cr3t", "s3cr3t-value"}); got != "x (redacted) y" {
		t.Fatalf("got %q", got)
	}
}

// A secret of several lines (a key file) is redacted line by line, as a log shows it, and in the
// form JSON escapes it to.
func TestAMultiLineSecretIsRedactedByLineAndEscaped(t *testing.T) {
	key := "-----BEGIN KEY-----\nAAAAsecretline1\nBBBB\"line2\"\n-----END KEY-----\n"
	var b strings.Builder
	r := NewRedactor(&b, []string{key})
	log := "  + input = <<-EOT\n      AAAAsecretline1\n      BBBB\"line2\"\n  EOT\n" +
		`{"value":"-----BEGIN KEY-----\nAAAAsecretline1\nBBBB\"line2\"\n-----END KEY-----\n"}` + "\n"
	r.Write([]byte(log))
	r.Close()
	for _, leak := range []string{"AAAAsecretline1", `BBBB"line2"`, `BBBB\"line2\"`} {
		if strings.Contains(b.String(), leak) {
			t.Errorf("%q left in %q", leak, b.String())
		}
	}
}

// What the operator's shell holds for OpenTofu never reaches a run: the runner's environment alone
// gives variables, encryption and the data directory.
func TestTheShellsOwnTofuVariablesNeverReachARun(t *testing.T) {
	t.Setenv("TF_VAR_x", "from-the-shell")
	t.Setenv("TF_ENCRYPTION", "shell")
	t.Setenv("TF_CLI_ARGS_plan", "-destroy")
	t.Setenv("TF_WORKSPACE", "other")
	t.Setenv("TF_LOG", "trace")
	t.Setenv("TF_LOG_PATH", "/tmp/x")
	t.Setenv("TF_CLI_CONFIG_FILE", "/tmp/cli.rc")
	t.Setenv("KEEP_ME", "1")
	r := &Runner{Root: ".", Drop: []string{"KEEP_ME_NOT"}}
	got := strings.Join(r.environ(), "\n")
	for _, k := range []string{"TF_VAR_x=", "TF_ENCRYPTION=", "TF_CLI_ARGS_plan=", "TF_WORKSPACE=", "TF_LOG=", "TF_LOG_PATH=", "TF_CLI_CONFIG_FILE="} {
		if strings.Contains(got, k) {
			t.Errorf("%s reached the run", k)
		}
	}
	if !strings.Contains(got, "KEEP_ME=1") {
		t.Error("the rest of the environment was dropped")
	}
	// The TF_* the tool sets itself reach the run.
	r.Env = []string{"TF_DATA_DIR=/d"}
	c := r.cmd(context.Background(), "version")
	if !strings.Contains(strings.Join(c.Env, "\n"), "TF_DATA_DIR=/d") {
		t.Error("the runner's own TF_DATA_DIR dropped")
	}
}

// A dropped name is that variable alone; one ending with `*`, every variable starting so. What the
// runner gives itself is never dropped.
func TestADroppedNameMayBeAPrefix(t *testing.T) {
	t.Setenv("SD_ONE", "shell")
	t.Setenv("SD_ONE_MORE", "shell")
	t.Setenv("SDX_A", "shell")
	t.Setenv("SDX_B", "shell")
	r := &Runner{Root: ".", Drop: []string{"SD_ONE", "SDX_*"}, Env: []string{"SDX_A=given"}}
	got := "\n" + strings.Join(r.cmd(context.Background(), "version").Env, "\n") + "\n"
	for kv, want := range map[string]bool{"SD_ONE=shell": false, "SD_ONE_MORE=shell": true, "SDX_A=shell": false, "SDX_B=shell": false, "SDX_A=given": true} {
		if strings.Contains(got, "\n"+kv+"\n") != want {
			t.Errorf("%s: %v, want %v", kv, !want, want)
		}
	}
}

// The job is in a process group of its own and is interrupted once, gracefully: a child that
// traps SIGINT finishes its shutdown and its exit is waited for.
func TestAJobIsInterruptedOnceAndWaitedForInItsOwnProcessGroup(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "run.log")
	f, _ := os.Create(log)
	c := exec.Command("sh", "-c", `trap 'echo interrupted; sleep 0.3; echo clean; exit 3' INT; echo started; while :; do sleep 0.1; done`)
	c.Stdout, c.Stderr = f, f
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	j := &Job{c: c, log: f}
	if pgid, _ := syscall.Getpgid(c.Process.Pid); pgid == syscall.Getpgrp() {
		t.Fatal("the job shares stowage-deploy's process group: the terminal's Ctrl-C would reach it")
	}
	time.Sleep(200 * time.Millisecond)
	j.Interrupt()
	err := j.Wait()
	out, _ := os.ReadFile(log)
	if !strings.Contains(string(out), "clean") {
		t.Fatalf("the child did not finish its shutdown: %q (%v)", out, err)
	}
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		t.Fatalf("want the child's own exit 3, got %v", err)
	}
}
