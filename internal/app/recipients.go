package app

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/ui"
)

// Recipients seals the store's sealed objects again for AGE_RECIPIENTS, under the operator's lock:
// the backup identities (a recipient removed, or the keys sealed for not recorded, makes a new
// one and retires the old: operator.Keys.Reseal), the keys recorded, then the operator's files.
// Each deployment whose boxes keep their own backups for other keys is named, with the reconfigure
// that gives them the new ones. It needs the store alone (LoadStore), whatever clouds they are on.
func (a *App) Recipients(ctx context.Context) error {
	if a.Env.Get("AGE_RECIPIENTS") == "" {
		return fmt.Errorf("AGE_RECIPIENTS names no one: give the operators' age public keys in .env")
	}
	a.warnClassic()
	release, err := a.lockOperator(ctx, "recipients", 0)
	if err != nil {
		return err
	}
	defer release()
	k := a.keys()
	res, err := k.Reseal(ctx)
	if err != nil {
		return err
	}
	switch {
	case res.None:
		ui.Say("no backup identity in the store yet: the first create, reconfigure or backup makes it, sealed for AGE_RECIPIENTS")
	case res.Rotated && res.Unrecorded:
		ui.Ok("a new backup identity (%s) for the backups from here on: the keys the last was sealed for were not recorded, so a removal is assumed; the last one retired, sealed for AGE_RECIPIENTS with the others (%d)", res.Public, res.Retired)
	case res.Rotated:
		ui.Ok("a new backup identity (%s) for the backups from here on, as %s left AGE_RECIPIENTS; the last one retired, sealed for AGE_RECIPIENTS with the others (%d)", res.Public, strings.Join(res.Removed, ", "), res.Retired)
	case len(res.Added) > 0:
		ui.Ok("the backup identity (%s) and the %d retired sealed for AGE_RECIPIENTS, %s added", res.Public, res.Retired, strings.Join(res.Added, ", "))
	default:
		ui.Ok("AGE_RECIPIENTS unchanged: the backup identity (%s) and the %d retired sealed for them again", res.Public, res.Retired)
	}
	if err := a.sealOperatorLocked(ctx); err != nil {
		return fmt.Errorf("the operator's files not sealed for AGE_RECIPIENTS: %w; once fixed, stowage-deploy recipients again", err)
	}
	ui.Ok("the operator's files sealed for AGE_RECIPIENTS")
	if res.None {
		return nil
	}
	stale, err := a.staleBackupSettings(ctx)
	if err != nil {
		return fmt.Errorf("the deployments whose boxes keep backups for other keys: %w", err)
	}
	for _, slug := range stale {
		ui.Say("%s: its boxes encrypt the backups they keep to other keys: stowage-deploy reconfigure %s", slug, slug)
	}
	return nil
}

// staleBackupSettings is the deployments one of whose units' recorded backup settings name other
// keys than a backup's now (the backup identity's and AGE_RECIPIENTS').
func (a *App) staleBackupSettings(ctx context.Context) ([]string, error) {
	_, want, err := a.keys().BackupRecipients(ctx)
	if err != nil {
		return nil, err
	}
	slugs, err := a.Slugs(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, slug := range slugs {
		dep, err := a.Record(ctx, slug)
		if err != nil {
			return nil, err
		}
		for _, ref := range dep.Refs() {
			inst, _ := dep.Get(ref)
			b, ok := inst.Settings["backup"].(map[string]any)
			if !ok {
				continue
			}
			if !sameKeys(recipientsOf(b["recipients"]), want) {
				out = append(out, slug)
				break
			}
		}
	}
	return out, nil
}

// recipientsOf is a recorded backup setting's recipients (a list read from JSON, or as written).
func recipientsOf(v any) []string {
	switch l := v.(type) {
	case []string:
		return l
	case []any:
		var out []string
		for _, x := range l {
			s, _ := x.(string)
			out = append(out, s)
		}
		return out
	}
	return nil
}

// sameKeys is whether a and b hold the same keys, in any order.
func sameKeys(a, b []string) bool {
	x, y := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	return strings.Join(x, "\n") == strings.Join(y, "\n")
}
