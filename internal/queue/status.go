package queue

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"orange/internal/item"
)

// errNoQueue means there is no queue to show; its message is the hint.
var errNoQueue = errors.New("no .orange/ found here or in any parent directory; run 'orange init' to create one")

// recentDone is how many completed items status lists.
const recentDone = 5

// StatusDir returns the absolute queue directory for status: dir if set
// (the -dir flag, which defaults to $AGENTS_DIR), else the nearest .orange/
// at or above cwd. Unlike main's resolveQueueDir it never exits, and nothing
// is created.
func StatusDir(dir, cwd string) (string, error) {
	if dir != "" {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("%s: %w", dir, errNoQueue)
		}
	} else {
		found, ok := Find(cwd)
		if !ok {
			return "", errNoQueue
		}
		dir = found
	}
	return filepath.Abs(dir)
}

// recentlyDone returns up to n of paths, newest modification time first,
// ties broken by name.
func recentlyDone(paths []string, n int) []string {
	type entry struct {
		path  string
		mtime time.Time
	}
	entries := make([]entry, 0, len(paths))
	for _, p := range paths {
		var mt time.Time
		if fi, err := os.Stat(p); err == nil {
			mt = fi.ModTime()
		}
		entries = append(entries, entry{p, mt})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].mtime.Equal(entries[j].mtime) {
			return entries[i].mtime.After(entries[j].mtime)
		}
		return entries[i].path < entries[j].path
	})
	if n > len(entries) {
		n = len(entries)
	}
	out := make([]string, n)
	for i := range out {
		out[i] = entries[i].path
	}
	return out
}

// WriteStatus writes the queue's items state by state (in workflow order),
// the completed count with the most recent completions, what is waiting
// for you, and the drafts with their full paths. It changes nothing; an
// unmigrated queue gets a hint.
func (q Queue) WriteStatus(w io.Writer) {
	fmt.Fprintf(w, "queue: %s\n", q.root)
	if q.hasLegacyFolders() {
		fmt.Fprintln(w, "old queue folders found; run 'orange run' to migrate")
	}
	byState := map[string][]string{}
	var unknown []string
	for _, p := range q.items() {
		s, err := q.itemState(p)
		if err != nil {
			unknown = append(unknown, p)
			continue
		}
		byState[s] = append(byState[s], p)
	}
	empty := true
	list := func(heading, suffix string, paths []string) {
		if len(paths) == 0 {
			return
		}
		empty = false
		fmt.Fprintf(w, "%s (%d)%s\n", heading, len(paths), suffix)
		for _, p := range paths {
			fmt.Fprintf(w, "  %s\n", filepath.Base(p))
		}
	}
	// In workflow order. A done item still in the queue (a failed move to
	// completed/, which the next run sweeps) is listed under done.
	for _, s := range q.wf.States {
		suffix := ""
		if s.Hint != "" {
			suffix = " — your turn"
		}
		list(s.Name, suffix, byState[s.Name])
	}
	list("unknown state", "", unknown)
	done := item.MdFiles(q.completed)
	fmt.Fprintf(w, "completed (%d)\n", len(done))
	if len(done) > 0 {
		empty = false
		recent := recentlyDone(done, recentDone)
		fmt.Fprintf(w, "  last %d:\n", len(recent))
		for _, p := range recent {
			fmt.Fprintf(w, "    %s\n", filepath.Base(p))
		}
	}
	if empty {
		fmt.Fprintln(w, "queue is empty; 'orange new' to write an item")
	}
	fmt.Fprintln(w)
	fmt.Fprint(w, waitingBlock(q.waitingLines()))
	if drafts := draftsBlock(q.draftLines()); drafts != "" {
		fmt.Fprintln(w)
		fmt.Fprint(w, drafts)
	}
}

// draftLines returns one "/full/path:LINE: draft: add /event when ready"
// line per draft (items with state: draft or no state: at all), so drafts
// can be opened straight from the status output. Drafts are not waiting:
// a person moves them along when they choose, so orange run doesn't list them.
func (q Queue) draftLines() []string {
	var lines []string
	for _, p := range q.itemsIn("draft") {
		lines = append(lines, fmt.Sprintf("%s:%d: draft: add %s when ready",
			p, item.LastHeadingLine(p), q.wf.Hint("draft")))
	}
	return lines
}

// draftsBlock formats draftLines for status; it is empty when there are none.
func draftsBlock(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return fmt.Sprintf("%d draft(s):\n%s\n", len(lines), strings.Join(lines, "\n"))
}
