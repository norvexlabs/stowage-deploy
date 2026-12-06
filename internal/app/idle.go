package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// StreamIdle is how long a box's backup or restore stream may move no byte once it flows, and
// BoxWork how long a box may work without one: before its backup's first byte (Stowage writes the
// whole backup on the box before it sends it) and after its restore's last (the box restores what
// it was given).
const (
	StreamIdle = 10 * time.Minute
	BoxWork    = 4 * time.Hour
)

// idleGuard stops a stream that moves no byte for its limit: its context is cancelled, and
// explain names why. The limit has no bound on the stream's whole length.
type idleGuard struct {
	mu     sync.Mutex
	last   time.Time
	limit  time.Duration
	why    string
	fired  string
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{} // a new limit: the watch re-armed at once
}

// watchIdle is a context cancelled once no byte moved through the guard for limit (why names it),
// and the guard. stop ends the watch.
func watchIdle(ctx context.Context, limit time.Duration, why string) (context.Context, *idleGuard, func()) {
	cctx, cancel := context.WithCancel(ctx)
	g := &idleGuard{last: time.Now(), limit: positive(limit), why: why, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1)}
	go g.watch()
	var once sync.Once
	return cctx, g, func() { once.Do(func() { close(g.done); cancel() }) }
}

// watch looks every twentieth of the current limit (it changes at a reader's end).
func (g *idleGuard) watch() {
	for {
		g.mu.Lock()
		every := max(g.limit/20, time.Millisecond)
		g.mu.Unlock()
		t := time.NewTimer(every)
		select {
		case <-g.done:
			t.Stop()
			return
		case <-g.wake:
			t.Stop()
		case now := <-t.C:
			g.mu.Lock()
			if now.Sub(g.last) >= g.limit {
				g.fired = g.why
				g.mu.Unlock()
				g.cancel()
				return
			}
			g.mu.Unlock()
		}
	}
}

func (g *idleGuard) touch() {
	g.mu.Lock()
	g.last = time.Now()
	g.mu.Unlock()
}

// then gives the stream limit more from now, for why (the box at work once it was given all).
func (g *idleGuard) then(limit time.Duration, why string) {
	g.mu.Lock()
	g.last, g.limit, g.why = time.Now(), positive(limit), why
	g.mu.Unlock()
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

// positive is limit, or StreamIdle when it is none (an App not made by Load).
func positive(limit time.Duration) time.Duration {
	if limit <= 0 {
		return StreamIdle
	}
	return limit
}

// explain is err, named for the guard's stop when it stopped the stream.
func (g *idleGuard) explain(err error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil && g.fired != "" {
		return fmt.Errorf("stopped: %s (%w)", g.fired, err)
	}
	return err
}

// Writer is w, each write a sign of life; at its first, the limit becomes after, for why.
func (g *idleGuard) Writer(w io.Writer, after time.Duration, why string) io.Writer {
	return &guardWriter{g: g, w: w, after: after, why: why}
}

// Reader is r, each read a sign of life; at its end, the limit becomes after, for why.
func (g *idleGuard) Reader(r io.Reader, after time.Duration, why string) io.Reader {
	return &guardReader{g: g, r: r, after: after, why: why}
}

type guardWriter struct {
	g       *idleGuard
	w       io.Writer
	after   time.Duration
	why     string
	started bool
}

func (w *guardWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if !w.started && n > 0 {
		w.started = true
		w.g.then(w.after, w.why)
	}
	w.g.touch()
	return n, err
}

type guardReader struct {
	g     *idleGuard
	r     io.Reader
	after time.Duration
	why   string
	ended bool
}

func (r *guardReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	switch {
	case errors.Is(err, io.EOF) && !r.ended:
		r.ended = true
		r.g.then(r.after, r.why)
	case n > 0:
		r.g.touch()
	}
	return n, err
}
