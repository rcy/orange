package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// A split item may itself be split, down to this depth: a top-level item is
// depth 0, its children depth 1, and so on. At the limit the planner's
// schema only allows "plan".
const maxSplitDepth = 2

// step is one child of a split, as written under "## Split".
type step struct {
	Title   string `json:"title"`
	Request string `json:"request"`
}

// latestPlanKind reports whether the item's latest planning section is a
// "## Plan (...)" or a "## Split (...)", or "" if it has neither.
func latestPlanKind(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	kind := ""
	for _, l := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(l, "## Plan ("):
			kind = "plan"
		case strings.HasPrefix(l, "## Split ("):
			kind = "split"
		}
	}
	return kind
}

var stepHeading = regexp.MustCompile(`^###\s+(?:Step\s+\d+\s*[:.)-]\s*)?(.*?)\s*$`)

// parseSteps reads the "### ..." subsections of the item's latest
// "## Split (...)" section, in file order. Each heading's text (minus an
// optional "Step N:" prefix) is the title; the lines below it are the
// request. Numbering comes from the order, so reordering by hand works.
func parseSteps(path string) ([]step, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "## Split (") {
			start = i + 1
		}
	}
	if start < 0 {
		return nil, errors.New("no '## Split' section")
	}
	var steps []step
	var body []string
	flush := func() {
		if len(steps) > 0 {
			steps[len(steps)-1].Request = strings.TrimSpace(strings.Join(body, "\n"))
		}
		body = nil
	}
	for _, l := range lines[start:] {
		if strings.HasPrefix(l, "## ") {
			break
		}
		if strings.HasPrefix(l, "### ") {
			flush()
			title := stepHeading.FindStringSubmatch(l)[1]
			steps = append(steps, step{Title: title})
			continue
		}
		body = append(body, l)
	}
	flush()
	for i, s := range steps {
		if s.Title == "" || s.Request == "" {
			return nil, fmt.Errorf("step %d has no title or no request", i+1)
		}
	}
	if len(steps) < 2 {
		return nil, fmt.Errorf("a split needs at least 2 steps, found %d", len(steps))
	}
	return steps, nil
}

// formatSplit renders a split for the item: the reason, then one
// "### Step N: title" subsection per step.
func formatSplit(reason string, steps []step) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(reason))
	for i, s := range steps {
		fmt.Fprintf(&b, "\n\n### Step %d: %s\n\n%s", i+1, strings.TrimSpace(s.Title), strings.TrimSpace(s.Request))
	}
	return b.String()
}

// itemBase is an item's name without ".md": what parent: and after: refer to.
func itemBase(name string) string { return strings.TrimSuffix(filepath.Base(name), ".md") }

// folders lists every queue folder that can hold items.
func (q queue) folders() []string {
	return []string{q.draft, q.ready, q.planning, q.planned, q.approved, q.split, q.hacking,
		q.blocked, q.review, q.accepted, q.mergeBlocked, q.done}
}

// findItem returns the path of the item named base in any queue folder.
func (q queue) findItem(base string) (string, bool) {
	for _, dir := range q.folders() {
		p := filepath.Join(dir, base+".md")
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

// waitingOn returns the item this one must wait for (its `after:`), or ""
// if it can go ahead because that item is in A--done/.
func (q queue) waitingOn(path string) string {
	fm, err := frontmatter(path)
	if err != nil || fm["after"] == "" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(q.done, fm["after"]+".md")); err == nil {
		return ""
	}
	return fm["after"]
}

// splitDepth counts the item's ancestors through parent: links.
func (q queue) splitDepth(path string) int {
	depth := 0
	for depth < 10 {
		fm, err := frontmatter(path)
		if err != nil || fm["parent"] == "" {
			break
		}
		depth++
		p, ok := q.findItem(fm["parent"])
		if !ok {
			break
		}
		path = p
	}
	return depth
}

// childrenOf returns the paths of all items whose parent: is base.
func (q queue) childrenOf(base string) []string {
	var kids []string
	for _, dir := range q.folders() {
		for _, p := range mdFiles(dir) {
			if fm, err := frontmatter(p); err == nil && fm["parent"] == base {
				kids = append(kids, p)
			}
		}
	}
	return kids
}

// splitItem turns an approved split (an item in 4-build/ whose latest
// planning section is "## Split") into child items in 1-plan/, removes the
// parent's unused worktree and branch, and moves the parent to 4--split/.
// The parent itself never changes code. On failure the parent goes to
// 6-BUILD-BLOCKED/ with a note.
func (q queue) splitItem(name string) (err error) {
	item := filepath.Join(q.approved, name)
	defer func() {
		if err == nil {
			return
		}
		body := fmt.Sprintf("tick could not split this item: %v\n\nFix it, then move this file back to %s.", err, folder(q.approved))
		if apErr := appendSection(item, "Blocked", body); apErr != nil {
			err = fmt.Errorf("%w (and could not append note: %v)", err, apErr)
		}
		if mvErr := os.Rename(item, filepath.Join(q.blocked, name)); mvErr != nil {
			err = fmt.Errorf("%w (and could not move to blocked: %v)", err, mvErr)
		}
		fmt.Fprintf(os.Stderr, "tick: BLOCKED %s: %v\n", name, err)
	}()

	fm, err := frontmatter(item)
	if err != nil {
		return err
	}
	repo, err := repoFor(item, q.defaultRepo())
	if err != nil {
		return err
	}
	steps, err := parseSteps(item) // as the file is now, so hand edits count
	if err != nil {
		return err
	}

	// Name the children and make sure none exist yet, before writing any.
	parent := itemBase(name)
	children := make([]string, len(steps))
	for i, s := range steps {
		title := slugFor(s.Title)
		if len(title) > 40 { // cut at a word boundary
			title = title[:40]
			if i := strings.LastIndex(title, "-"); i > 0 {
				title = title[:i]
			}
			title = strings.TrimRight(title, "-.")
		}
		children[i] = fmt.Sprintf("%s-%d-%s", parent, i+1, title)
		if p, ok := q.findItem(children[i]); ok {
			return fmt.Errorf("a child item already exists: %s", p)
		}
	}

	request := itemRequest(item)
	for i, s := range steps {
		var b strings.Builder
		b.WriteString("---\n")
		for _, k := range []string{"repo", "test", "base"} {
			if fm[k] != "" {
				fmt.Fprintf(&b, "%s: %s\n", k, fm[k])
			}
		}
		fmt.Fprintf(&b, "parent: %s\n", parent)
		if i > 0 {
			fmt.Fprintf(&b, "after: %s\n", children[i-1])
		}
		b.WriteString("---\n")
		fmt.Fprintf(&b, "%s\n\n## Context\n\nThis is step %d of %d of a larger job, `%s`. Earlier steps are already merged into the code you are looking at; later steps come after this one, so leave their work to them.\n\nThe whole job:\n\n%s\n\nAll steps:\n\n",
			strings.TrimSpace(s.Request), i+1, len(steps), parent, quote(request))
		for j, t := range steps {
			marker := ""
			if j == i {
				marker = "  ← this step"
			}
			fmt.Fprintf(&b, "%d. %s%s\n", j+1, t.Title, marker)
		}
		if err := os.WriteFile(filepath.Join(q.ready, children[i]+".md"), []byte(b.String()), 0o644); err != nil {
			return err
		}
	}

	// The parent's worktree and branch were made at planning but never used.
	var notes []string
	slug := slugFor(name)
	branch := "orange/" + slug
	if wt, err := worktreePath(repo, slug); err == nil {
		if _, err := os.Stat(wt); err == nil {
			if dirty, _ := git(wt, "status", "--porcelain", "--untracked-files=no"); dirty != "" {
				notes = append(notes, fmt.Sprintf("Kept worktree `%s`: it has uncommitted changes to tracked files.", wt))
			} else if _, err := git(repo, "worktree", "remove", "--force", wt); err != nil {
				notes = append(notes, fmt.Sprintf("Could not remove worktree `%s`: %v", wt, err))
			} else {
				notes = append(notes, fmt.Sprintf("Removed the unused worktree `%s`.", wt))
			}
		}
	}
	if _, err := git(repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		if _, err := git(repo, "branch", "-d", branch); err != nil {
			notes = append(notes, fmt.Sprintf("Kept branch `%s`: %v", branch, err))
		} else {
			notes = append(notes, fmt.Sprintf("Deleted the unused branch `%s`.", branch))
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%d steps, created in `%s`. Each is planned only after the one before it is merged.\n\n", len(steps), folder(q.ready))
	for i, c := range children {
		fmt.Fprintf(&b, "%d. `%s`\n", i+1, c)
	}
	if len(notes) > 0 {
		b.WriteString("\n" + strings.Join(notes, "\n"))
	}
	if err := appendSection(item, "Split into", b.String()); err != nil {
		return err
	}
	if err := os.Rename(item, filepath.Join(q.split, name)); err != nil {
		return err
	}
	fmt.Printf("tick: split %s into %d steps (first: %s)\n", name, len(steps), children[0])
	return nil
}

// itemRequest returns the item's body before its first "## " heading,
// without the frontmatter: the original request.
func itemRequest(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	i := 0
	if len(lines) > 0 && lines[0] == "---" {
		for i = 1; i < len(lines) && lines[i] != "---"; i++ {
		}
		i++
	}
	var out []string
	for ; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			break
		}
		out = append(out, lines[i])
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// quote renders text as a markdown blockquote.
func quote(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight("> "+l, " ")
	}
	return strings.Join(lines, "\n")
}

var squashedLine = regexp.MustCompile("as `([0-9a-f]{4,})`: (.*)$")

// finishParents moves each parent in 4--split/ whose children are all in
// A--done/ there too, with a summary of what landed.
func (q queue) finishParents() {
	for _, path := range mdFiles(q.split) {
		name := filepath.Base(path)
		kids := q.childrenOf(itemBase(name))
		if len(kids) == 0 {
			fmt.Fprintf(os.Stderr, "tick: WARNING %s is in %s but has no children\n", name, folder(q.split))
			continue
		}
		var b strings.Builder
		done := true
		for _, k := range kids {
			if filepath.Dir(k) != q.done {
				done = false
				break
			}
			line := "- `" + itemBase(k) + "`"
			if data, err := os.ReadFile(k); err == nil {
				for _, l := range strings.Split(string(data), "\n") {
					if m := squashedLine.FindStringSubmatch(l); m != nil {
						line = fmt.Sprintf("- `%s`: `%s` %s", itemBase(k), m[1], m[2])
					}
				}
			}
			b.WriteString(line + "\n")
		}
		if !done {
			continue
		}
		body := fmt.Sprintf("All %d steps have landed:\n\n%s", len(kids), b.String())
		if err := appendSection(path, "Done", body); err != nil {
			fmt.Fprintf(os.Stderr, "tick: WARNING %s: %v\n", name, err)
			continue
		}
		if err := os.Rename(path, filepath.Join(q.done, name)); err != nil {
			fmt.Fprintf(os.Stderr, "tick: WARNING %s: %v\n", name, err)
			continue
		}
		fmt.Printf("tick: finished %s (all %d steps merged)\n", name, len(kids))
	}
}

// stuckChild returns the first child of a split parent that's waiting in a
// blocked folder, and that folder, or "", "" if none is.
func (q queue) stuckChild(parentPath string) (string, string) {
	for _, k := range q.childrenOf(itemBase(parentPath)) {
		if d := filepath.Dir(k); d == q.blocked || d == q.mergeBlocked {
			return itemBase(k), folder(d)
		}
	}
	return "", ""
}
