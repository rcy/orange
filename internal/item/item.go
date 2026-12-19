// Package item reads and writes a work item's markdown file: its
// frontmatter, appended sections, and the trailing /event and # State records.
package item

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Now is the clock for # State lines; tests replace it.
var Now = time.Now

// Stamp is the time format of # State lines and ## sections.
const Stamp = "2006-01-02 15:04"

// Frontmatter returns the key: value pairs between the leading --- lines.
func Frontmatter(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fm := map[string]string{}
	s := bufio.NewScanner(f)
	if s.Scan() && s.Text() == "---" {
		for s.Scan() && s.Text() != "---" {
			if k, v, ok := strings.Cut(s.Text(), ":"); ok {
				fm[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
	}
	return fm, s.Err()
}

// SetFrontmatter returns data with key set to value in its frontmatter: the
// key's line is replaced, or added before the closing ---. Without a
// frontmatter block, one holding just the key is prepended.
func SetFrontmatter(data []byte, key, value string) []byte {
	entry := key + ": " + value + "\n"
	lines := strings.SplitAfter(string(data), "\n")
	if len(lines) > 0 && strings.TrimRight(lines[0], "\r\n") == "---" {
		for j := 1; j < len(lines); j++ {
			if strings.TrimRight(lines[j], "\r\n") != "---" {
				continue
			}
			for i := 1; i < j; i++ {
				if k, _, ok := strings.Cut(lines[i], ":"); ok && strings.TrimSpace(k) == key {
					lines[i] = entry
					return []byte(strings.Join(lines, ""))
				}
			}
			out := append(append(append([]string{}, lines[:j]...), entry), lines[j:]...)
			return []byte(strings.Join(out, ""))
		}
	}
	return []byte("---\n" + entry + "---\n" + string(data))
}

// WriteAtomic replaces path with data through a temporary file in the same
// folder (".<name>.tmp", which MdFiles never lists) and a rename.
func WriteAtomic(path string, data []byte) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// AppendSection appends "## <heading> (<timestamp>)" and body to the item.
func AppendSection(path, heading, body string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "\n\n## %s (%s)\n\n%s\n", heading, time.Now().Format(Stamp), strings.TrimSpace(body))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// LogPathFor is where a stage's agent run saves its log.
func LogPathFor(dir, name, stage string) string {
	return stampedPath(dir, name, stage, ".jsonl")
}

// DiffPathFor is where a build-review run saves the branch's diff.
func DiffPathFor(dir, name string) string {
	return stampedPath(dir, name, "review", ".diff")
}

// stampedPath returns <dir>/<name without .md>-<stage>-<timestamp><ext>.
func stampedPath(dir, name, stage, ext string) string {
	stamp := time.Now().Format("20060102-150405")
	return fmt.Sprintf("%s/%s-%s-%s%s", dir, strings.TrimSuffix(name, ".md"), stage, stamp, ext)
}

// LastHeadingLine returns the 1-based line number of the last "## " heading
// in the file, or 1 if there is none.
func LastHeadingLine(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 1
	}
	last := 1
	for i, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, "## ") {
			last = i + 1
		}
	}
	return last
}

// MdFiles returns the sorted *.md files in dir.
func MdFiles(dir string) []string {
	paths, _ := filepath.Glob(filepath.Join(dir, "*.md"))
	sort.Strings(paths)
	return paths
}

var (
	recordLine = regexp.MustCompile(`^(tx|state):\s*(\S+)\s*$`)
	stateMark  = regexp.MustCompile(`^# State (\S+)(?:\s|$)`)
	// eventLine is the short event form: a line that is only "/<event>".
	eventLine  = regexp.MustCompile(`^/([A-Za-z][A-Za-z0-9_-]*)$`)
)

// IsRecord reports whether line is an event record ("/event", or a legacy
// "tx: event"), a "# State" line, or a legacy "state:" record (written before
// states moved to the frontmatter).
func IsRecord(line string) bool {
	l := strings.TrimSpace(line)
	return recordLine.MatchString(l) || stateMark.MatchString(l) || eventLine.MatchString(l)
}

// LastRecordIn returns the last non-blank line of data as a record: kind is
// "event" (a "/event" line or a legacy "tx: event" one) or "state" (a
// "# State" line or a legacy "state:" one), line its 1-based line number.
// kind is "" if that line isn't a record.
func LastRecordIn(data string) (kind, value string, line int) {
	lines := strings.Split(data, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if m := recordLine.FindStringSubmatch(l); m != nil {
			if m[1] == "tx" {
				return "event", m[2], i + 1
			}
			return m[1], m[2], i + 1
		}
		if m := eventLine.FindStringSubmatch(l); m != nil {
			return "event", m[1], i + 1
		}
		if m := stateMark.FindStringSubmatch(l); m != nil {
			return "state", m[1], i + 1
		}
		return "", "", 0
	}
	return "", "", 0
}

// LastRecord is LastRecordIn for the item at path.
func LastRecord(path string) (kind, value string, line int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", "", 0
	}
	return LastRecordIn(string(data))
}

// PendingEvent returns the event of an item's trailing "/event" (or legacy
// "tx: event") line, or "".
func PendingEvent(path string) (string, int) {
	if kind, value, line := LastRecord(path); kind == "event" {
		return value, line
	}
	return "", 0
}

// StateLine is the "# State" line recording a move to state.
func StateLine(state string) string {
	return "# State " + state + " " + Now().Format(Stamp)
}

// TransitionBody returns data after event moves it to state to: state: set
// in the frontmatter, then "/event" (unless data already ends with that
// event, as "/event" or a legacy "tx: event") and a "# State" line appended,
// each after a blank line.
func TransitionBody(data []byte, to, event string) []byte {
	data = SetFrontmatter(data, "state", to)
	kind, value, _ := LastRecordIn(string(data))
	s := strings.TrimRight(string(data), " \t\r\n")
	if kind != "event" || value != event {
		s += "\n\n/" + event
	}
	return []byte(s + "\n\n" + StateLine(to) + "\n")
}
