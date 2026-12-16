package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// errNoQueue means there is no queue to show; its message is the hint.
var errNoQueue = errors.New("no .orange/ found here or in any parent directory; run 'orange init' to create one")

// recentDone is how many completed items status lists.
const recentDone = 5

// statusQueueDir returns the absolute queue directory for status: dir if set
// (the -dir flag, which defaults to $AGENTS_DIR), else the nearest .orange/
// at or above cwd. Unlike resolveQueueDir it never exits, and nothing is
// created.
func statusQueueDir(dir, cwd string) (string, error) {
	if dir != "" {
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("%s: %w", dir, errNoQueue)
		}
	} else {
		found, ok := findQueue(cwd)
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

// writeStatus writes the queue's items folder by folder, the completed
// count with the most recent completions, and what is waiting for you.
func (q queue) writeStatus(w io.Writer) {
	fmt.Fprintf(w, "queue: %s\n", q.root)
	empty := true
	for _, dir := range q.folders() {
		if dir == q.done {
			continue
		}
		paths := mdFiles(dir)
		if len(paths) == 0 {
			continue
		}
		empty = false
		fmt.Fprintf(w, "%s (%d)\n", folder(dir), len(paths))
		for _, p := range paths {
			fmt.Fprintf(w, "  %s\n", filepath.Base(p))
		}
	}
	done := mdFiles(q.done)
	fmt.Fprintf(w, "%s (%d completed)\n", folder(q.done), len(done))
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
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("orange status", flag.ExitOnError)
	dir := fs.String("dir", os.Getenv("AGENTS_DIR"), "queue directory (default $AGENTS_DIR, else the nearest .orange/)")
	fs.Parse(args)

	cwd, err := os.Getwd()
	if err != nil {
		fatalf("%v", err)
	}
	root, err := statusQueueDir(*dir, cwd)
	if err != nil {
		fatalf("%v", err)
	}
	newQueue(root).writeStatus(os.Stdout)
}
