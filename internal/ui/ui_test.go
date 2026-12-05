package ui

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"time"
)

const boxed = "\x1b[31m╷\x1b[0m\n" +
	"\x1b[31m│\x1b[0m \x1b[1;31mError: \x1b[0mResource precondition failed\n" +
	"\x1b[31m│\x1b[0m \n" +
	"\x1b[31m│\x1b[0m PRO2-XS is out of stock in nl-ams-1.\n" +
	"\x1b[31m╵\x1b[0m\n" +
	"plain noise in between\n" +
	"╷\n│ Warning: Resource targeting is in effect\n│ \n│ a note\n╵\n"

func TestEachBoxedErrorAndWarningIsOneBlockWithoutItsBox(t *testing.T) {
	got := ErrorBlocks(boxed)
	want := []string{
		"Error: Resource precondition failed\n\nPRO2-XS is out of stock in nl-ams-1.",
		"Warning: Resource targeting is in effect\n\na note",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestALogWithNoErrorHasNoBlock(t *testing.T) {
	if got := ErrorBlocks("Apply complete! Resources: 1 added\n"); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

func TestTheLatestResourceLineIsTheLastOneItsIdDropped(t *testing.T) {
	log := "module.vm.a: Creating...\n" +
		"module.vm.a: Creation complete after 1s [id=nl-ams-2/abc]\n" +
		"\x1b[1mmodule.vm.b: Still creating... [10s elapsed]\x1b[0m\n" +
		"some other line\n"
	if got := Latest(log); got != "module.vm.b: Still creating... [10s elapsed]" {
		t.Fatalf("got %q", got)
	}
	if got := Latest("nothing here\n"); got != "" {
		t.Fatalf("got %q", got)
	}
}

// A job that counts its interrupts and ends a little after the first.
type countingJob struct {
	mu    sync.Mutex
	n     int
	ended chan struct{}
}

func (j *countingJob) Interrupt() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.n++
	if j.n == 1 {
		go func() { time.Sleep(200 * time.Millisecond); close(j.ended) }()
	}
}

func (j *countingJob) Wait() error { <-j.ended; return errors.New("exit status 1") }

func TestWithoutATerminalTwoSigintsInterruptTheJobOnceAndItIsWaitedFor(t *testing.T) {
	j := &countingJob{ended: make(chan struct{})}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = syscall.Kill(syscall.Getpid(), syscall.SIGINT)
		time.Sleep(20 * time.Millisecond)
		_ = syscall.Kill(syscall.Getpid(), syscall.SIGINT)
	}()
	err := plainWait(guard(j))
	if !errors.Is(err, ErrInterrupted) {
		t.Fatalf("got %v, want ErrInterrupted", err)
	}
	if j.n != 1 {
		t.Fatalf("interrupted %d times, want once", j.n)
	}
}

func TestAPlainTableAlignsItsColumns(t *testing.T) {
	Styled = false
	got := Table([]string{"SLUG", "POWER"}, [][]string{{"acme", "on"}, {"a-longer-one", "off"}})
	want := "SLUG          POWER\nacme          on\na-longer-one  off"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(got, "\x1b") {
		t.Fatal("colour codes in a plain table")
	}
}

// A job waited for by several readers (the display, then the plain wait it falls back to) runs its
// own Wait once: its one result for all.
type onceJob struct{ waits atomic.Int32 }

func (j *onceJob) Interrupt() {}
func (j *onceJob) Wait() error {
	j.waits.Add(1)
	time.Sleep(50 * time.Millisecond)
	return errors.New("its one result")
}

func TestAGuardedJobIsWaitedForOnceWhoeverWaits(t *testing.T) {
	j := &onceJob{}
	g := guard(j)
	a, b := g.Wait(), plainWait(g)
	if a == nil || b == nil || a.Error() != "its one result" || b.Error() != a.Error() {
		t.Fatalf("got %v and %v", a, b)
	}
	if n := j.waits.Load(); n != 1 {
		t.Fatalf("the job's Wait ran %d times", n)
	}
}

func TestTruncationCutsByCharacterNeverInsideOne(t *testing.T) {
	got := truncate("module.vm.x[\"données\"]: Creating...", 20)
	if !utf8.ValidString(got) || lipgloss.Width(got) > 20 || !strings.HasSuffix(got, "…") {
		t.Fatalf("got %q (%d cells)", got, lipgloss.Width(got))
	}
	if truncate("short", 20) != "short" {
		t.Fatal("a fitting text cut")
	}
}

// A job that ends well despite its interrupt (it had finished) reports its own success.
type finishingJob struct{ ended chan struct{} }

func (j *finishingJob) Interrupt()  { close(j.ended) }
func (j *finishingJob) Wait() error { <-j.ended; return nil }

func TestAnInterruptedJobThatSucceededReportsItsSuccess(t *testing.T) {
	g := guard(&finishingJob{ended: make(chan struct{})})
	g.Interrupt()
	if err := g.Wait(); err != nil {
		t.Fatalf("got %v, want the job's own success", err)
	}
}

// A forget is its own action: shown and counted as kept in the cloud, never as a replacement.
func TestAForgetIsShownAndCountedAsItsOwn(t *testing.T) {
	Styled = false
	var b strings.Builder
	showPlan(&b, []Change{{"create", "a.x"}, {"forget", "a.y"}, {"delete,create", "a.z"}}, nil)
	got := b.String()
	for _, want := range []string{"⊘ a.y (forgotten: kept in the cloud)", "± a.z", "1 to add, 0 to change, 1 to replace, 0 to destroy, 1 to forget"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}
