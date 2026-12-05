package unit

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Header is a run log's first line: which deployment, unit and run it is of. A log's name alone
// cannot say (a slug and a unit both may hold dashes): `logs <slug>` reads this line.
func Header(slug, ref, run string) string {
	return fmt.Sprintf("# stowage-deploy slug=%s unit=%s run=%s", slug, ref, run)
}

// LogInfo is a run log, as its header names it.
type LogInfo struct {
	Path, Slug, Unit, Run string
}

// Logs is the run logs under <cache>/logs, oldest first; with a slug, that deployment's alone.
func Logs(cache, slug string) ([]LogInfo, error) {
	files, err := filepath.Glob(filepath.Join(cache, "logs", "*.log"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []LogInfo
	for _, f := range files {
		li, ok := readHeader(f)
		if !ok || (slug != "" && li.Slug != slug) {
			continue
		}
		out = append(out, li)
	}
	return out, nil
}

func readHeader(path string) (LogInfo, bool) {
	f, err := os.Open(path)
	if err != nil {
		return LogInfo{}, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return LogInfo{}, false
	}
	rest, ok := strings.CutPrefix(sc.Text(), "# stowage-deploy ")
	if !ok {
		return LogInfo{}, false
	}
	li := LogInfo{Path: path}
	for _, kv := range strings.Fields(rest) {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "slug":
			li.Slug = v
		case "unit":
			li.Unit = v
		case "run":
			li.Run = v
		}
	}
	return li, li.Slug != ""
}
