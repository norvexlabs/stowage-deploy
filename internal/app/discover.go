package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/model"
	"github.com/norvexlabs/stowage-deploy/internal/stowagecli"
	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// stdout is where a changelog is printed (a test's buffer).
var stdout io.Writer = os.Stdout

// Newer is `releases <product>`: the product's pin and what its channel holds after it.
type Newer struct {
	Pin *model.Pin
	// Revision is the pinned version's latest signed revision when it is not the pin's (0: it is).
	Revision int
	// Releases are the channel's releases after the pinned version, in the release scheme's
	// order (Stowage's), a yanked one marked.
	Releases []stowagecli.Listed
}

// Newer lists the releases after product's pin on its channel, read from the registry alone, each
// signed by a release key; and the pinned version's latest revision when another than the pin's.
func (a *App) Newer(ctx context.Context, product string) (*Newer, error) {
	p, err := model.ReadPin(a.Home, product)
	if err != nil {
		return nil, err
	}
	if a.Releases == nil {
		return nil, errors.New("no stowage to read the releases with")
	}
	l, err := a.Releases.After(ctx, p.From, p.Channel, p.Version)
	if err != nil {
		return nil, err
	}
	r, err := a.Releases.Resolve(ctx, stowagecli.Want{Repo: p.From, Version: p.Version, Channel: p.Channel, AllowYanked: true})
	if err != nil {
		return nil, err
	}
	n := &Newer{Pin: p, Releases: l.Releases}
	if r.Release.Revision != p.Revision {
		n.Revision = r.Release.Revision
	}
	return n, nil
}

// Section is one release's part of a changelog.
type Section struct {
	Version  string
	Revision int
	Yanked   bool
	Text     string
}

// Changelog is product's changelog read from its signed releases: version's section alone when
// given; else each release after the pin on its channel up to to (to empty: the latest).
func (a *App) Changelog(ctx context.Context, product, version, to string) ([]Section, error) {
	if version != "" && to != "" {
		return nil, fmt.Errorf("give a version or --to, not both: a version is its section alone, --to the sections from the pin to it")
	}
	p, err := model.ReadPin(a.Home, product)
	if err != nil {
		return nil, err
	}
	if a.Releases == nil {
		return nil, errors.New("no stowage to read the releases with")
	}
	if version != "" {
		if err := model.ValidVersion(version); err != nil {
			return nil, err
		}
		r, err := a.Releases.Resolve(ctx, stowagecli.Want{Repo: p.From, Version: version, Channel: p.Channel, AllowYanked: true})
		if err != nil {
			return nil, err
		}
		return []Section{{Version: r.Release.Version, Revision: r.Release.Revision, Yanked: r.Yanked, Text: r.Changelog}}, nil
	}
	return a.sectionsAfter(ctx, p, to)
}

// sectionsAfter is each release after p on its channel up to to ("": the latest), refused when to
// is not after p there.
func (a *App) sectionsAfter(ctx context.Context, p *model.Pin, to string) ([]Section, error) {
	l, err := a.Releases.After(ctx, p.From, p.Channel, p.Version)
	if err != nil {
		return nil, err
	}
	var out []Section
	for _, r := range l.Releases {
		out = append(out, Section{Version: r.Version, Revision: r.Revision, Yanked: r.Yanked, Text: r.Changelog})
		if r.Version == to {
			return out, nil
		}
	}
	if to != "" {
		return nil, notAfter{fmt.Errorf("%s is not after the pin %s on %s: `stowage-deploy releases %s` lists those that are", to, p.Version, p.Channel, p.Product)}
	}
	return out, nil
}

// notAfter is sectionsAfter's refusal of a version not after the pin.
type notAfter struct{ error }

// PrintSections writes sections to w, each headed by its version, revision and yank.
func PrintSections(w io.Writer, sections []Section) {
	for i, s := range sections {
		if i > 0 {
			fmt.Fprintln(w)
		}
		mark := ""
		if s.Yanked {
			mark = "  " + ui.Out.Yellow("yanked")
		}
		fmt.Fprintf(w, "%s%s\n", ui.Out.Bold(fmt.Sprintf("## %s (revision %d)", s.Version, s.Revision)), mark)
		text := strings.TrimRight(s.Text, "\n")
		if text == "" {
			text = ui.Out.Dim("(no changelog in its release)")
		}
		fmt.Fprintln(w, text)
	}
}

// pinChangelog prints the changelog from product's current pin to version before pin moves it
// there: when the pin follows the same installer repository on channel ("": the pin's) and
// version comes after it. A version that does not is warned of (pin goes on: moving back is
// pin's choice); a list Stowage refuses (a scheme it cannot order) is warned of too.
func (a *App) pinChangelog(ctx context.Context, product, from, channel, version string) error {
	cur, err := model.ReadPin(a.Home, product)
	if err != nil || cur.From != from || (channel != "" && channel != cur.Channel) || cur.Version == version {
		return nil // a first pin, another repository or channel, or the same version: nothing to compare
	}
	sections, err := a.sectionsAfter(ctx, cur, version)
	var refused *stowagecli.Refused
	switch {
	case errors.As(err, &refused):
		ui.Warn("no changelog from the pin %s: %v", cur.Version, err)
		return nil
	case errors.As(err, new(notAfter)):
		ui.Warn("%s is not after the pin %s on %s (before it, on another channel, or not published there): no changelog", version, cur.Version, cur.Channel)
		return nil
	case err != nil:
		return err
	}
	ui.Say("changes from the pin %s to %s:", cur.Version, version)
	PrintSections(stdout, sections)
	return nil
}
