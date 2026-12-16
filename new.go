package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"orange/internal/agent"
	"orange/internal/item"
)

// newItemComment is the first line of the file `orange new` opens. It is
// removed from what you write.
const newItemComment = "# write a brief description of work you want done"

var itemNumber = regexp.MustCompile(`^(\d+)-`)

// nextItemNumber is one more than the highest leading number on any item in
// the queue or in completed/, or 1 if there are none.
func (q queue) nextItemNumber() int {
	max := 0
	for _, dir := range q.itemDirs() {
		for _, p := range item.MdFiles(dir) {
			m := itemNumber.FindStringSubmatch(filepath.Base(p))
			if m == nil {
				continue
			}
			if n, err := strconv.Atoi(m[1]); err == nil && n > max {
				max = n
			}
		}
	}
	return max + 1
}

// cleanDescription removes the template comment and surrounding whitespace.
func cleanDescription(raw string) string {
	var kept []string
	for _, l := range strings.Split(raw, "\n") {
		if strings.TrimSpace(l) == newItemComment {
			continue
		}
		kept = append(kept, l)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// fallbackSlug names an item from the first non-empty line of its
// description.
func fallbackSlug(desc string) string {
	for _, l := range strings.Split(desc, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if s := shortSlug(l, 40); s != "" {
			return s
		}
		break
	}
	return "item"
}

// slugger names a work item from its description.
type slugger func(desc string) (string, error)

const slugSchema = `{"type":"object","properties":{"slug":{"type":"string"}},"required":["slug"]}`

const slugPrompt = "The work item description is on stdin. Return a short kebab-case slug " +
	"(2-5 lowercase words, ASCII letters, digits and dashes only) naming the work. " +
	"Do not include a number prefix."

// claudeSlug asks Claude, with no tools, in an empty directory, for a slug.
func (q queue) claudeSlug(desc string) (string, error) {
	tmpDir, err := os.MkdirTemp("", "orange-new-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir)

	// The description file lives outside the working directory so the
	// working directory stays empty.
	in, err := os.CreateTemp("", "orange-new-desc-*.md")
	if err != nil {
		return "", err
	}
	defer os.Remove(in.Name())
	if _, err := in.WriteString(desc + "\n"); err != nil {
		in.Close()
		return "", err
	}
	if err := in.Close(); err != nil {
		return "", err
	}

	ev, err := agent.Run{
		Dir:       tmpDir,
		Stdin:     in.Name(),
		Prompt:    slugPrompt,
		LogPath:   filepath.Join(q.logDir, "new-"+time.Now().Format("20060102-150405")+".jsonl"),
		Tools:     nil,
		InitExtra: []string{structuredOutputTool},
		Allowed:   []string{structuredOutputTool},
		MaxTurns:  "3",
		Extra:     []string{"--json-schema", slugSchema, "--model", "haiku"},
	}.Start()
	if err != nil {
		return "", err
	}
	var res struct {
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(ev.StructuredOutput, &res); err != nil {
		return "", fmt.Errorf("reading the slug: %w", err)
	}
	s := shortSlug(res.Slug, 40)
	if s == "" {
		return "", errors.New("claude returned an empty slug")
	}
	return s, nil
}

// newItem writes desc to .orange/N-slug.md in state draft and returns its
// path. If slug fails, the slug comes from the description's first line
// instead.
func (q queue) newItem(desc string, slug slugger) (string, error) {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return "", errors.New("empty description; nothing created")
	}
	s, err := slug(desc)
	if err == nil {
		s = shortSlug(s, 40)
		if s == "" {
			err = errors.New("empty slug")
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "couldn't get a slug from claude (%v); using the first line\n", err)
		s = fallbackSlug(desc)
	}
	path := filepath.Join(q.root, fmt.Sprintf("%d-%s.md", q.nextItemNumber(), s))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	body := string(item.SetFrontmatter([]byte(desc+"\n"), "state", "draft")) + "\n" + item.StateLine("draft") + "\n"
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}

// editDescription opens $EDITOR (default vi) on a temp file starting with
// newItemComment and returns what was written, minus the comment.
func editDescription() (string, error) {
	f, err := os.CreateTemp("", "orange-new-*.md")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.WriteString(newItemComment + "\n\n"); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}

	editor := os.Getenv("EDITOR")
	if editor == "" {
		editor = "vi"
	}
	cmd := exec.Command("sh", "-c", editor+` "$1"`, "sh", tmp)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("editor %q: %w", editor, err)
	}
	data, err := os.ReadFile(tmp)
	if err != nil {
		return "", err
	}
	return cleanDescription(string(data)), nil
}

func runNew(args []string) {
	fs := flag.NewFlagSet("orange new", flag.ExitOnError)
	dir := fs.String("dir", os.Getenv("AGENTS_DIR"), "queue directory (default $AGENTS_DIR, else the nearest .orange/)")
	fs.Parse(args)

	q := newQueue(resolveQueueDir(*dir))
	if err := q.setup(); err != nil {
		fatalf("%v", err)
	}
	desc, err := editDescription()
	if err != nil {
		fatalf("%v", err)
	}
	if desc == "" {
		fmt.Fprintln(os.Stderr, "empty description; nothing created")
		os.Exit(1)
	}
	path, err := q.newItem(desc, q.claudeSlug)
	if err != nil {
		fatalf("%v", err)
	}
	fmt.Printf("created %s\n", path)
}
