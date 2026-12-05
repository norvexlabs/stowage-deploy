package ui

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// Job is a run in progress: interrupted once (OpenTofu then saves its state and releases its lock
// before it ends; a second interrupt would stop it at once, so none is ever sent), waited for.
type Job interface {
	Interrupt()
	Wait() error
}

// ErrInterrupted is a run the operator stopped: it ended gracefully, its state saved.
var ErrInterrupted = errors.New("interrupted: OpenTofu stopped, its state saved")

var resourceLine = regexp.MustCompile(`: (Creating|Creation complete|Modifying|Modifications complete|Destroying|Destruction complete|Still [a-z]+\.\.\.|Refreshing state|Reading)`)
var idSuffix = regexp.MustCompile(` \[id=[^\]]*\]`)

// Latest is the last resource line OpenTofu wrote to a run's log, its id dropped.
func Latest(log string) string {
	lines := strings.Split(StripANSI(log), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if resourceLine.MatchString(lines[i]) {
			return idSuffix.ReplaceAllString(strings.TrimSpace(lines[i]), "")
		}
	}
	return ""
}

// Progress waits for job, showing label, the time so far and the run's latest resource line from
// logPath. Ctrl-C interrupts the job once and waits for its graceful end (ErrInterrupted).
func Progress(label, logPath string, job Job) error {
	g := guard(job)
	if !Interactive {
		return plainWait(g)
	}
	m := model{label: label, log: logPath, job: g, start: time.Now()}
	m.spin = spinner.New(spinner.WithSpinner(spinner.MiniDot), spinner.WithStyle(lipgloss.NewStyle().Foreground(colAccent)))
	p := tea.NewProgram(m, tea.WithOutput(os.Stderr), tea.WithoutSignalHandler())
	if _, err := p.Run(); err != nil {
		// The display failed (no terminal to read keys from, a reader's error): the job goes on,
		// waited for as without one — its one result, its one interrupt carried over.
		return plainWait(g)
	}
	return g.result()
}

// guarded is a job waited for once (its result kept for every reader) and interrupted at most
// once, whoever asks.
type guarded struct {
	job         Job
	done        chan struct{}
	err         error
	once        sync.Once
	interrupted atomic.Bool
}

func guard(j Job) *guarded {
	g := &guarded{job: j, done: make(chan struct{})}
	go func() { g.err = j.Wait(); close(g.done) }()
	return g
}

// Interrupt interrupts the job the first time alone.
func (g *guarded) Interrupt() {
	g.once.Do(func() { g.interrupted.Store(true); g.job.Interrupt() })
}

// Wait is the job's one result.
func (g *guarded) Wait() error { <-g.done; return g.result() }

// result is the job's own: ErrInterrupted only when it was interrupted and failed (a run that
// finished despite the interrupt succeeded, and says so).
func (g *guarded) result() error {
	if g.interrupted.Load() && g.err != nil {
		return fmt.Errorf("%w (%v)", ErrInterrupted, g.err)
	}
	return g.err
}

// plainWait is Progress without a terminal: a SIGINT or SIGTERM to stowage-deploy interrupts the job once.
func plainWait(g *guarded) error {
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sig)
	for {
		select {
		case <-sig:
			if !g.interrupted.Load() {
				g.Interrupt()
				Warn("interrupting: it stops gracefully first")
			}
		case <-g.done:
			return g.result()
		}
	}
}

type model struct {
	label, log string
	job        *guarded
	start      time.Time
	spin       spinner.Model
	latest     string
	finished   bool
}

type tick struct{}
type finished struct{}

func (m model) Init() tea.Cmd {
	return tea.Batch(m.spin.Tick, m.poll(), m.wait())
}

func (m model) poll() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return tick{} })
}

func (m model) wait() tea.Cmd {
	return func() tea.Msg { <-m.job.done; return finished{} }
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		if msg.Type == tea.KeyCtrlC {
			m.job.Interrupt() // once, whatever the presses
		}
		return m, nil
	case tick:
		if b, err := os.ReadFile(m.log); err == nil {
			m.latest = Latest(string(b))
		}
		return m, m.poll()
	case finished:
		m.finished = true
		return m, tea.Quit
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m model) View() string {
	if m.finished {
		return ""
	}
	el := time.Since(m.start).Round(time.Second)
	detail, paint := m.latest, Dim
	if m.job.interrupted.Load() {
		detail, paint = "stopping gracefully (a run saves its state and releases its lock); Ctrl-C again does nothing", Yellow
	}
	w, _ := termWidth()
	head := fmt.Sprintf("%s %s %s ", m.spin.View(), m.label, Dim(fmt.Sprintf("%dm%02ds", int(el.Minutes()), int(el.Seconds())%60)))
	if room := w - lipgloss.Width(head) - 1; room > 10 && detail != "" {
		return head + paint(truncate(detail, room))
	}
	return head
}

// truncate cuts plain text to n cells, by runes (never inside a character), marking the cut.
func truncate(s string, n int) string {
	if lipgloss.Width(s) <= n {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r))+1 > n {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

// Wait waits for job with no progress line (its output streamed elsewhere): a SIGINT or SIGTERM
// interrupts it once.
func Wait(job Job) error { return plainWait(guard(job)) }
