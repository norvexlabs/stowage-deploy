// Package tofu runs OpenTofu in a unit's root: a long run (init, plan, apply) in a process group of
// its own, its output to the run's log with every secret value redacted, interrupted once on
// request; a short one (show, output, state list) captured.
package tofu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Runner is OpenTofu in one root, with one working directory (TF_DATA_DIR) and environment.
type Runner struct {
	Root string
	// Env is KEY=VALUE added to stowage-deploy's own environment: TF_DATA_DIR, TF_ENCRYPTION,
	// TF_VAR_*, the cloud's keys. It is never written anywhere.
	Env []string
	// Drop is the variables of stowage-deploy's own environment OpenTofu must not see.
	Drop []string
	// Secrets is every secret value this runner's environment carries: replaced by "(redacted)"
	// wherever OpenTofu would write it to a log or an error.
	Secrets []string

	mu  sync.Mutex
	ran [][]string
}

// Ran is every argument list this runner started tofu with, in order: what the process list
// showed of each run.
func (r *Runner) Ran() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]string, len(r.ran))
	for i, a := range r.ran {
		out[i] = append([]string(nil), a...)
	}
	return out
}

// Binary is the tofu program run.
var Binary = "tofu"

// Look refuses a run before it begins when Binary cannot be found (a scheduled job's PATH is
// often bare), naming it, rather than at its first OpenTofu command.
func Look() error {
	if _, err := exec.LookPath(Binary); err != nil {
		if strings.ContainsRune(Binary, os.PathSeparator) {
			return fmt.Errorf("OpenTofu %s cannot be run: %w (stowage-deploy runs it: OpenTofu 1.13 or later)", Binary, err)
		}
		return fmt.Errorf("OpenTofu (%s) cannot be run from PATH=%s: %w (stowage-deploy runs it: install OpenTofu 1.13 or later, or give its directory in PATH, which a cron job's leaves bare)", Binary, os.Getenv("PATH"), err)
	}
	return nil
}

func (r *Runner) cmd(ctx context.Context, args ...string) *exec.Cmd {
	argv := append([]string{"-chdir=" + r.Root}, args...)
	r.mu.Lock()
	r.ran = append(r.ran, append([]string(nil), argv...))
	r.mu.Unlock()
	c := exec.CommandContext(ctx, Binary, argv...)
	c.Env = append(r.environ(), r.Env...)
	return c
}

// environ is stowage-deploy's own environment less every TF_* variable: OpenTofu takes those from
// the runner alone (Env: the TF_* the tool sets), since the operator's shell's (TF_VAR_*,
// TF_WORKSPACE, TF_CLI_ARGS*, TF_CLI_CONFIG_FILE, TF_LOG*…) would change a run behind its plan.
func (r *Runner) environ() []string {
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		drop := strings.HasPrefix(k, "TF_")
		for _, d := range r.Drop {
			if k == d {
				drop = true
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}

// Interactive runs tofu on the terminal (stowage-deploy tf): its input and output the operator's,
// the terminal's Ctrl-C its own (stowage-deploy ignores it meanwhile).
func (r *Runner) Interactive(args ...string) error {
	c := r.cmd(context.Background(), args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	signal.Ignore(os.Interrupt)
	defer signal.Reset(os.Interrupt)
	return c.Run()
}

// Job is a long run in progress.
type Job struct {
	c   *exec.Cmd
	log *os.File
	out *Redactor
}

// Start runs tofu with args, appending its output to the file logPath (header its first line when
// the file is new). The run is in a process group of its own, out of the terminal's reach: only
// Interrupt stops it.
func (r *Runner) Start(logPath, header string, args ...string) (*Job, error) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	var w io.Writer = f
	if Verbose {
		w = io.MultiWriter(f, os.Stderr)
	}
	out := NewRedactor(w, r.Secrets)
	if st, err := f.Stat(); err == nil && st.Size() == 0 && header != "" {
		fmt.Fprintf(out, "%s\n", header)
	}
	fmt.Fprintf(out, "\n$ tofu %s\n", strings.Join(redact(args), " "))
	c := r.cmd(context.Background(), args...)
	c.Stdout, c.Stderr, c.Stdin = out, out, nil
	// A session of its own: out of the terminal's reach (only Interrupt stops it), and a descendant
	// that would read the terminal (a passphrase prompt) fails, never waits stopped for ever.
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		_ = out.Close()
		f.Close()
		return nil, err
	}
	return &Job{c: c, log: f, out: out}, nil
}

// Interrupt sends OpenTofu one SIGINT: it finishes what is in flight, saves its state and
// releases its lock, then ends.
func (j *Job) Interrupt() { _ = j.c.Process.Signal(syscall.SIGINT) }

// Wait waits for the run's end.
func (j *Job) Wait() error {
	err := j.c.Wait()
	if j.out != nil {
		_ = j.out.Close()
	}
	j.log.Close()
	return err
}

// Verbose streams every run's output to the terminal too (stowage-deploy -v), with no progress
// line.
var Verbose bool

// Run starts tofu and waits for it under ui.Progress: label shown, Ctrl-C interrupting it once.
func (r *Runner) Run(label, logPath, header string, args ...string) error {
	j, err := r.Start(logPath, header, args...)
	if err != nil {
		return err
	}
	if Verbose {
		ui.Say("%s", label)
		return ui.Wait(j)
	}
	return ui.Progress(label, logPath, j)
}

// Output runs a short tofu command and returns its standard output (its errors, redacted, in the
// error). The output is held in memory only: `show -json` holds sensitive values.
func (r *Runner) Output(args ...string) ([]byte, error) {
	return r.Feed(nil, args...)
}

// Feed is Output with in as the command's standard input, held in memory only (state push -: a
// state in clear never reaches a file).
func (r *Runner) Feed(in []byte, args ...string) ([]byte, error) {
	var out, errb bytes.Buffer
	c := r.cmd(context.Background(), args...)
	c.Stdout, c.Stderr = &out, &errb
	if in != nil {
		c.Stdin = bytes.NewReader(in)
	}
	if err := c.Run(); err != nil {
		msg := RedactString(strings.TrimSpace(ui.StripANSI(errb.String())), r.Secrets)
		return out.Bytes(), fmt.Errorf("tofu %s: %w: %s", args[0], err, msg)
	}
	return out.Bytes(), nil
}

// StateList is the addresses the state holds; none for a state never written.
func (r *Runner) StateList() ([]string, error) {
	out, err := r.Output("state", "list")
	if err != nil {
		if strings.Contains(err.Error(), "No state file was found") {
			return nil, nil
		}
		return nil, err
	}
	var addrs []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			addrs = append(addrs, l)
		}
	}
	return addrs, nil
}

// redact hides a -var's value when its name says it is a secret (none is ever given so: values go
// by a var-file, secrets by the environment), so a log never holds one by accident.
func redact(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = a
		if i > 0 && args[i-1] == "-var" {
			if k, _, ok := strings.Cut(a, "="); ok && (strings.Contains(k, "password") || strings.Contains(k, "key") || strings.Contains(k, "token") || strings.Contains(k, "secret")) {
				out[i] = k + "=…"
			}
		}
	}
	return out
}

// MinSecret is the shortest value redacted: a shorter one would blank ordinary words of a log.
const MinSecret = 4

// Redacted is what a secret value is replaced with.
const Redacted = "(redacted)"

// RedactString is s with every secret (of MinSecret bytes or more) replaced, the longest first.
func RedactString(s string, secrets []string) string {
	for _, v := range sortedSecrets(secrets) {
		s = strings.ReplaceAll(s, v, Redacted)
	}
	return s
}

// sortedSecrets is every form a secret may take in OpenTofu's output, the longest first: the
// value, each of its lines (a log is matched line by line, and a key file is many), and each as
// JSON escapes it (a value shown in a JSON document or a quoted string).
func sortedSecrets(secrets []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if len(v) >= MinSecret && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, v := range secrets {
		forms := []string{v}
		for _, l := range strings.Split(v, "\n") {
			forms = append(forms, strings.TrimSpace(strings.TrimSuffix(l, "\r")))
		}
		for _, f := range forms {
			add(f)
			if b, err := json.Marshal(f); err == nil {
				add(string(b[1 : len(b)-1]))
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// Redactor writes whole lines to w, every secret replaced: a value is never cut across two writes,
// since it is matched within a line. Close writes the last, unfinished line.
type Redactor struct {
	w       io.Writer
	secrets []string
	mu      sync.Mutex
	buf     []byte
}

// NewRedactor is a Redactor of secrets onto w.
func NewRedactor(w io.Writer, secrets []string) *Redactor {
	return &Redactor{w: w, secrets: sortedSecrets(secrets)}
}

func (r *Redactor) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	i := bytes.LastIndexByte(r.buf, '\n')
	if i < 0 {
		return len(p), nil
	}
	if err := r.flush(r.buf[:i+1]); err != nil {
		return 0, err
	}
	r.buf = append(r.buf[:0], r.buf[i+1:]...)
	return len(p), nil
}

func (r *Redactor) flush(b []byte) error {
	s := string(b)
	for _, v := range r.secrets {
		s = strings.ReplaceAll(s, v, Redacted)
	}
	_, err := io.WriteString(r.w, s)
	return err
}

// Close writes what is left.
func (r *Redactor) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf) == 0 {
		return nil
	}
	err := r.flush(r.buf)
	r.buf = nil
	return err
}
