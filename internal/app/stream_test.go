package app

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/norvexlabs/stowage-deploy/internal/spool"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

// bigArchive is a backup run's archive of size bytes of object, generated as it is read (never
// whole in memory): one age object, the dump. cut > 0 fails the stream after cut bytes of it.
// at runs once, half way through.
func bigArchive(size, cut int64, at func()) io.Reader {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		if err := tw.WriteHeader(&tar.Header{Name: "db-20261010T030000Z-2026.12.3-r1.pgdump.age", Mode: 0o600, Size: size, Typeflag: tar.TypeReg}); err != nil {
			pw.CloseWithError(err)
			return
		}
		body := io.MultiReader(strings.NewReader("age-encryption.org/v1\n"), io.LimitReader(zeros{}, size-int64(len("age-encryption.org/v1\n"))))
		var once sync.Once
		w := &halfway{w: tw, at: size / 2, fn: func() {
			if at != nil {
				once.Do(at)
			}
		}}
		if cut > 0 {
			if _, err := io.Copy(w, io.LimitReader(body, cut)); err != nil {
				pw.CloseWithError(err)
				return
			}
			pw.CloseWithError(errors.New("the box's disk failed"))
			return
		}
		if _, err := io.Copy(w, body); err != nil {
			pw.CloseWithError(err)
			return
		}
		pw.CloseWithError(tw.Close())
	}()
	return pr
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// halfway is w, fn run once at bytes written.
type halfway struct {
	w      io.Writer
	n, at  int64
	fn     func()
	called bool
}

func (h *halfway) Write(p []byte) (int, error) {
	n, err := h.w.Write(p)
	h.n += int64(n)
	if !h.called && h.n >= h.at {
		h.called = true
		h.fn()
	}
	return n, err
}

// discarding is a store keeping a backup's sha256 in place of its bytes: what the test measures is
// the flow's memory, not the store's. As a versioned bucket, a Delete keeps them; a Purge does not.
type discarding struct {
	store.Store
	mu   sync.Mutex
	sums map[string]string
}

func (d *discarding) PutFrom(ctx context.Context, key string, r io.Reader, size int64) error {
	if !strings.HasSuffix(key, ".age") || strings.HasSuffix(key, ".export.age") || !strings.Contains(key, "/backups/") {
		return d.Store.PutFrom(ctx, key, r, size)
	}
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil || n != size {
		return errors.New("short")
	}
	d.mu.Lock()
	d.sums[key] = hex.EncodeToString(h.Sum(nil))
	d.mu.Unlock()
	return nil
}

func (d *discarding) Purge(ctx context.Context, key string) error {
	d.mu.Lock()
	delete(d.sums, key)
	d.mu.Unlock()
	return d.Store.Purge(ctx, key)
}

func emptyDir(t *testing.T, dir string) {
	t.Helper()
	e, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(e) > 0 {
		t.Fatalf("%s holds %d files", dir, len(e))
	}
}

// A box's backup streams through this machine: an archive far larger than what the run allocates
// is pulled, checked and stored; the spool file holding it has no name even while it is written;
// a stream that fails half way stores nothing of that box and leaves no file. Not parallel: the
// run's allocations are measured, and another test's would count.
func TestABigBackupStreamsAndLeavesNothing(t *testing.T) {
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	d := &discarding{Store: fl.a.Store, sums: map[string]string{}}
	fl.a.Store = d
	const size = 64 << 20
	h := sha256.New()
	if _, err := io.Copy(h, bigArchive(size, 0, nil)); err != nil {
		t.Fatal(err)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	hub := fl.f.Box("192.0.2.50")
	hub.Info, _ = json.Marshal(map[string]any{"object": "db-20261010T030000Z-2026.12.3-r1.pgdump.age", "sha256": sum, "bytes": size,
		"release": map[string]any{"version": "2026.12.3", "revision": 1}})
	dir := spool.Dir(fl.a.Cache)
	var during []os.DirEntry
	var duringErr error
	hub.ArchiveFrom = func() io.Reader {
		return bigArchive(size, 0, func() { during, duringErr = os.ReadDir(dir) })
	}
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	if err := fl.a.Backup(ctx, []string{"acme"}, BackupOpts{}); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&m1)
	if a := m1.TotalAlloc - m0.TotalAlloc; a > size/4 {
		t.Fatalf("a %d MiB backup allocated %d MiB: held in memory", size>>20, a>>20)
	}
	set, err := fl.a.latestSet(ctx, "acme")
	if err != nil || set == nil {
		t.Fatalf("%v %v", set, err)
	}
	if got := d.sums[fl.a.Layout.Backup("acme", set.Time, "base", "hub")]; got != sum || set.Units["base"].Boxes["hub"].SHA256 != sum {
		t.Fatalf("stored %s, set %s, pulled %s", got, set.Units["base"].Boxes["hub"].SHA256, sum)
	}
	if duringErr != nil || len(during) != 0 {
		t.Fatalf("the spool while the stream ran: %d files (%v)", len(during), duringErr)
	}
	emptyDir(t, dir)

	// Cut half way: the box's backup fails, nothing of it stored, nothing left here.
	hub.ArchiveFrom = func() io.Reader { return bigArchive(size, size/2, nil) }
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second))) // another set's second
	_, _, err = fl.a.backupOne(ctx, "acme", BackupOpts{})
	if err == nil || !strings.Contains(err.Error(), "the box's disk failed") {
		t.Fatalf("a stream cut half way: %v", err)
	}
	keys, _ := fl.a.Store.List(ctx, fl.a.Layout.Backups("acme"))
	for k := range d.sums {
		if !strings.Contains(k, "/"+set.Time+"/") {
			t.Fatalf("a failed backup left %s", k)
		}
	}
	for _, k := range keys {
		if !strings.Contains(k, "/"+set.Time+"/") {
			t.Fatalf("a failed backup left %s", k)
		}
	}
	emptyDir(t, dir)
}

// The idle guard stops a stream that moves no byte for its limit, and names why; a stream that
// moves is never stopped, however long; a writer's first byte and a reader's end change the limit.
func TestTheIdleGuardStopsAStillStream(t *testing.T) {
	t.Parallel()
	ctx, g, stop := watchIdle(context.Background(), 400*time.Millisecond, "still")
	defer stop()
	w := g.Writer(io.Discard, 400*time.Millisecond, "still")
	for i := 0; i < 60; i++ { // moving: 600 ms, past the limit
		time.Sleep(10 * time.Millisecond)
		w.Write([]byte("x"))
	}
	if ctx.Err() != nil {
		t.Fatal("stopped while it moved")
	}
	<-ctx.Done()
	if err := g.explain(errors.New("killed")); err == nil || !strings.Contains(err.Error(), "stopped: still") {
		t.Fatalf("%v", err)
	}

	// A reader's end: the limit given after holds from then.
	ctx, g, stop2 := watchIdle(context.Background(), 100*time.Millisecond, "idle")
	defer stop2()
	if _, err := io.ReadAll(g.Reader(strings.NewReader("all"), time.Hour, "the box did not end")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("stopped within the limit given once all was read")
	}
	if err := g.explain(errors.New("x")); err.Error() != "x" {
		t.Fatalf("explained a stream it did not stop: %v", err)
	}
	ctx, g, stop3 := watchIdle(context.Background(), time.Hour, "idle")
	defer stop3()
	io.ReadAll(g.Reader(strings.NewReader("all"), 10*time.Millisecond, "the box did not end"))
	<-ctx.Done()
	if err := g.explain(errors.New("killed")); !strings.Contains(err.Error(), "the box did not end") {
		t.Fatalf("%v", err)
	}

	// A writer's first byte: the limit before it is the long one, the one after it the short.
	ctx, g, stop4 := watchIdle(context.Background(), time.Hour, "no first byte")
	defer stop4()
	g.Writer(io.Discard, 10*time.Millisecond, "idle after").Write([]byte("x"))
	<-ctx.Done()
	if err := g.explain(errors.New("killed")); !strings.Contains(err.Error(), "idle after") {
		t.Fatalf("%v", err)
	}
}

// slowArchive is archive, its first byte sent after first, then cut short and stalled (stall
// set) until release closes.
type slowArchive struct {
	r       io.Reader
	first   time.Duration
	started bool
	stall   bool
	sent    int
	release chan struct{}
}

func (s *slowArchive) Read(p []byte) (int, error) {
	if !s.started {
		s.started = true
		time.Sleep(s.first)
	}
	if s.stall && s.sent > 0 {
		<-s.release
		return 0, io.ErrUnexpectedEOF
	}
	if len(p) > 512 {
		p = p[:512]
	}
	n, err := s.r.Read(p)
	s.sent += n
	return n, err
}

// A box's backup may take BoxWork before its first byte (the box writes the whole backup first),
// then no StreamIdle without one; a box's restore may take BoxWork once its archive is sent. Each
// limit passed stops the stream, naming it.
func TestABoxsStreamIsStoppedOnlyWhenIdle(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	fl.a.StreamIdle, fl.a.BoxWork = 150*time.Millisecond, 5*time.Second
	hub := fl.f.Box("192.0.2.50")
	archive := hub.Archive
	sum := sha256.Sum256(archive)
	hub.Info, _ = json.Marshal(map[string]any{"object": "gamma-full.age", "sha256": hex.EncodeToString(sum[:]), "bytes": len(archive),
		"release": map[string]any{"version": "2026.12.3", "revision": 1}})
	// Its first byte after three idle limits: backed up.
	hub.ArchiveFrom = func() io.Reader { return &slowArchive{r: bytes.NewReader(archive), first: 450 * time.Millisecond} }
	if _, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{}); err != nil {
		t.Fatalf("a backup slow to start: %v", err)
	}
	// Stalled after its first bytes: stopped.
	release := make(chan struct{})
	defer close(release)
	hub.ArchiveFrom = func() io.Reader { return &slowArchive{r: bytes.NewReader(archive), stall: true, release: release} }
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	start := time.Now()
	if _, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{}); err == nil || !strings.Contains(err.Error(), "no byte of the box's backup moved for 150ms") {
		t.Fatalf("a stalled backup: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second { // BoxWork is 5 s: the idle limit stopped it
		t.Fatalf("a stalled backup stopped after %s", d)
	}
	// No first byte within BoxWork: stopped.
	fl.a.BoxWork = 200 * time.Millisecond
	hub.ArchiveFrom = func() io.Reader { return &slowArchive{r: bytes.NewReader(archive), first: time.Second} }
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	if _, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{}); err == nil || !strings.Contains(err.Error(), "the box sent no byte of its backup within 200ms") {
		t.Fatalf("a backup that never starts: %v", err)
	}
	// A restore whose box never ends it: stopped BoxWork after its archive, the run named to
	// take it up.
	hub.ArchiveFrom = nil
	hub.RestoreHangs = true
	err := fl.a.Restore(ctx, "acme", RestoreOpts{})
	if len(hub.Restored) != 0 {
		t.Fatalf("a restore that never ended recorded as done (%d)", len(hub.Restored))
	}
	if err == nil || !strings.Contains(err.Error(), "the box did not end its restore within 200ms of its archive") || !strings.Contains(err.Error(), "restore acme") {
		t.Fatalf("a restore that never ends: %v", err)
	}
}

// versioned is a versioned bucket: a Delete hides an object but keeps its bytes (kept); a Purge
// removes every version.
type versioned struct {
	store.Store
	mu   sync.Mutex
	kept map[string]bool
}

func (v *versioned) Delete(ctx context.Context, key string) error {
	if _, err := v.Store.Get(ctx, key); err == nil {
		v.mu.Lock()
		v.kept[key] = true
		v.mu.Unlock()
	}
	return v.Store.Delete(ctx, key)
}

func (v *versioned) Purge(ctx context.Context, key string) error {
	v.mu.Lock()
	delete(v.kept, key)
	v.mu.Unlock()
	return v.Store.Delete(ctx, key)
}

// keptObjects is the backups' objects a Delete left the bytes of, claims aside (a claim holds a
// time alone).
func (v *versioned) keptObjects() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []string
	for k := range v.kept {
		if strings.Contains(k, "/backups/") && !strings.HasSuffix(k, "/claimed") {
			out = append(out, k)
		}
	}
	return out
}

// stuck is a store whose write of a set's description fails after it stored it, that cannot purge
// a key ending in suffix (a Delete of it would succeed: only a delete marker, on a versioned
// bucket), and, with claimStays, cannot delete a claim.
type stuck struct {
	store.Store
	suffix     string
	claimStays bool
}

func (s *stuck) Put(ctx context.Context, key string, data []byte) error {
	if strings.HasSuffix(key, "/set.json") {
		_ = s.Store.Put(ctx, key, data)
		return errors.New("the store went away")
	}
	return s.Store.Put(ctx, key, data)
}

func (s *stuck) Purge(ctx context.Context, key string) error {
	if s.suffix != "" && strings.HasSuffix(key, s.suffix) {
		return errors.New("access denied: DeleteObjectVersion")
	}
	return s.Store.Purge(ctx, key)
}

func (s *stuck) Delete(ctx context.Context, key string) error {
	if s.claimStays && strings.HasSuffix(key, "/claimed") {
		return errors.New("access denied")
	}
	return s.Store.Delete(ctx, key)
}

// A backup whose set.json write failed after the store kept it leaves no set: its set.json goes
// with its backups. A key whose purge failed is named as maybe left, never deleted in its place
// (a delete marker would hide it), and the claim is kept while it is; a claim that cannot be
// deleted is named.
func TestAFailedBackupLeavesNoSetAndNamesWhatItCouldNotRemove(t *testing.T) {
	t.Parallel()
	fl := newFlows(t)
	ctx := context.Background()
	if err := fl.createStaged("acme", nil); err != nil {
		t.Fatal(err)
	}
	fl.armBackups()
	whole := fl.a.Store
	fl.a.Store = &stuck{Store: whole, suffix: "/base.edge.age"}
	_, _, err := fl.a.backupOne(ctx, "acme", BackupOpts{})
	fl.a.Store = whole
	if err == nil {
		t.Fatal("backed up with no set.json")
	}
	if set, _ := fl.a.latestSet(ctx, "acme"); set != nil {
		t.Fatalf("a failed backup is a set: %s", set.Time)
	}
	keys, _ := whole.List(ctx, fl.a.Layout.Backups("acme"))
	var edge, claim string
	for _, k := range keys {
		switch {
		case strings.HasSuffix(k, "/base.edge.age"):
			edge = k
		case strings.HasSuffix(k, "/claimed"):
			claim = k
		default:
			t.Fatalf("a failed backup left %s", k)
		}
	}
	if edge == "" || claim == "" {
		t.Fatalf("left %v: the key it could not purge (not deleted in its place) and the claim, kept", keys)
	}
	if !strings.Contains(err.Error(), "may still be in the store") || !strings.Contains(err.Error(), edge) || !strings.Contains(err.Error(), claim) {
		t.Fatalf("what may be left is not named: %v", err)
	}

	// Everything purged, the claim not deleted: named.
	if err := whole.Delete(ctx, edge); err != nil {
		t.Fatal(err)
	}
	if err := whole.Delete(ctx, claim); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	fl.a.Store = &stuck{Store: whole, claimStays: true}
	_, _, err = fl.a.backupOne(ctx, "acme", BackupOpts{})
	fl.a.Store = whole
	keys, _ = whole.List(ctx, fl.a.Layout.Backups("acme"))
	if err == nil || len(keys) != 1 || !strings.HasSuffix(keys[0], "/claimed") || !strings.Contains(err.Error(), "its claim "+keys[0]+" is left") {
		t.Fatalf("a claim it could not delete: %v, left %v", err, keys)
	}
}

// The watch takes a new limit at once (a first byte after a long wait for it), and a limit of
// none is StreamIdle's, never an instant stop.
func TestTheIdleGuardTakesANewLimitAtOnce(t *testing.T) {
	t.Parallel()
	ctx, g, stop := watchIdle(context.Background(), time.Hour, "no first byte")
	defer stop()
	time.Sleep(100 * time.Millisecond) // the watch armed for the hour's limit
	g.Writer(io.Discard, 50*time.Millisecond, "idle after").Write([]byte("x"))
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second): // the old limit's watch would look again in 3 minutes
		t.Fatal("the new limit was not taken at once")
	}
	ctx, _, stop2 := watchIdle(context.Background(), 0, "none")
	defer stop2()
	time.Sleep(100 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("a limit of none stopped the stream at once")
	}
}
