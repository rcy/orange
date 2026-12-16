package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"orange/internal/gitutil"
	"orange/internal/item"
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
		if item.IsRecord(l) { // tx:/state: lines after the section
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

// itemDirs lists the folders that hold items: the queue (in progress) and
// completed/.
func (q queue) itemDirs() []string { return []string{q.root, q.completed} }

// findItem returns the path of the item named base, in progress or completed.
func (q queue) findItem(base string) (string, bool) {
	for _, dir := range q.itemDirs() {
		p := filepath.Join(dir, base+".md")
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

// waitingOn returns the item this one must wait for (its `after:`), or ""
// if it can go ahead because that item is in completed/.
func (q queue) waitingOn(path string) string {
	fm, err := item.Frontmatter(path)
	if err != nil || fm["after"] == "" {
		return ""
	}
	if _, err := os.Stat(filepath.Join(q.completed, fm["after"]+".md")); err == nil {
		return ""
	}
	return fm["after"]
}

// splitDepth counts the item's ancestors through parent: links.
func (q queue) splitDepth(path string) int {
	depth := 0
	for depth < 10 {
		fm, err := item.Frontmatter(path)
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

// lineageNumbers returns the leading item numbers of the item at path and
// its ancestors through parent: links, closest first. Names without a
// leading number are skipped; the walk stops at a missing parent.
func (q queue) lineageNumbers(path string) []string {
	var nums []string
	for depth := 0; depth <= 10; depth++ {
		if m := itemNumber.FindStringSubmatch(filepath.Base(path)); m != nil {
			nums = append(nums, m[1])
		}
		fm, err := item.Frontmatter(path)
		if err != nil || fm["parent"] == "" {
			break
		}
		p, ok := q.findItem(fm["parent"])
		if !ok {
			break
		}
		path = p
	}
	return nums
}

// childrenOf returns the paths of all items whose parent: is base.
func (q queue) childrenOf(base string) []string {
	var kids []string
	for _, dir := range q.itemDirs() {
		for _, p := range item.MdFiles(dir) {
			if fm, err := item.Frontmatter(p); err == nil && fm["parent"] == base {
				kids = append(kids, p)
			}
		}
	}
	return kids
}

// splitItem turns an approved split (an item in state build whose latest
// planning section is "## Split") into child items in state plan, removes
// the parent's unused worktree and branch, and moves the parent to state
// split. The parent itself never changes code. On failure the parent goes
// to build-blocked with a note.
func (q queue) splitItem(itemPath string) (err error) {
	name := filepath.Base(itemPath)
	defer func() {
		if err == nil {
			return
		}
		body := fmt.Sprintf("tick could not split this item: %v\n\nFix it, then add `tx: retry` at the end of this file.", err)
		if apErr := item.AppendSection(itemPath, "Blocked", body); apErr != nil {
			err = fmt.Errorf("%w (and could not append note: %v)", err, apErr)
		}
		if _, mvErr := q.fire(itemPath, "fail"); mvErr != nil {
			err = fmt.Errorf("%w (and could not move to blocked: %v)", err, mvErr)
		}
		fmt.Fprintf(os.Stderr, "BLOCKED %s: %v\n", name, err)
	}()

	fm, err := item.Frontmatter(itemPath)
	if err != nil {
		return err
	}
	repo, err := repoFor(itemPath, q.defaultRepo())
	if err != nil {
		return err
	}
	steps, err := parseSteps(itemPath) // as the file is now, so hand edits count
	if err != nil {
		return err
	}

	// Name the children and make sure none exist yet, before writing any.
	// Each child gets a new item number, then the numbers of the item being
	// split and its ancestors (closest first), then the step's slug:
	// 1-parent-task splits into 2-1-child-task, 3-1-other-child-task.
	parent := itemBase(name)
	children := make([]string, len(steps))
	n := q.nextItemNumber()
	prefix := strings.Join(q.lineageNumbers(itemPath), "-")
	for i, s := range steps {
		title := shortSlug(s.Title, 40)
		if title == "" {
			title = "step"
		}
		if prefix == "" {
			children[i] = fmt.Sprintf("%d-%s", n+i, title)
		} else {
			children[i] = fmt.Sprintf("%d-%s-%s", n+i, prefix, title)
		}
		if p, ok := q.findItem(children[i]); ok {
			return fmt.Errorf("a child item already exists: %s", p)
		}
	}

	request := itemRequest(itemPath)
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
		b.WriteString("state: plan\n---\n")
		fmt.Fprintf(&b, "%s\n\n## Context\n\nThis is step %d of %d of a larger job, `%s`. Earlier steps are already merged into the code you are looking at; later steps come after this one, so leave their work to them.\n\nThe whole job:\n\n%s\n\nAll steps:\n\n",
			strings.TrimSpace(s.Request), i+1, len(steps), parent, quote(request))
		for j, t := range steps {
			marker := ""
			if j == i {
				marker = "  ← this step"
			}
			fmt.Fprintf(&b, "%d. %s%s\n", j+1, t.Title, marker)
		}
		b.WriteString("\n" + item.StateLine("plan") + "\n")
		f, err := os.OpenFile(filepath.Join(q.root, children[i]+".md"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		if _, err := f.WriteString(b.String()); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}

	// The parent's worktree and branch were made at planning but never used.
	var notes []string
	slug := slugFor(name)
	branch := "orange/" + slug
	if wt, err := gitutil.WorktreePath(repo, slug); err == nil {
		if _, err := os.Stat(wt); err == nil {
			if dirty, _ := gitutil.Run(wt, "status", "--porcelain", "--untracked-files=no"); dirty != "" {
				notes = append(notes, fmt.Sprintf("Kept worktree `%s`: it has uncommitted changes to tracked files.", wt))
			} else if _, err := gitutil.Run(repo, "worktree", "remove", "--force", wt); err != nil {
				notes = append(notes, fmt.Sprintf("Could not remove worktree `%s`: %v", wt, err))
			} else {
				notes = append(notes, fmt.Sprintf("Removed the unused worktree `%s`.", wt))
			}
		}
	}
	if _, err := gitutil.Run(repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		if _, err := gitutil.Run(repo, "branch", "-d", branch); err != nil {
			notes = append(notes, fmt.Sprintf("Kept branch `%s`: %v", branch, err))
		} else {
			notes = append(notes, fmt.Sprintf("Deleted the unused branch `%s`.", branch))
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%d steps, created in `%s/`. Each is planned only after the one before it is merged.\n\n", len(steps), queueDirName)
	for i, c := range children {
		fmt.Fprintf(&b, "%d. `%s`\n", i+1, c)
	}
	if len(notes) > 0 {
		b.WriteString("\n" + strings.Join(notes, "\n"))
	}
	if err := item.AppendSection(itemPath, "Split into", b.String()); err != nil {
		return err
	}
	if _, err := q.fire(itemPath, "split"); err != nil {
		return err
	}
	fmt.Printf("split %s into %d steps (first: %s)\n", name, len(steps), children[0])
	return nil
}

// itemRequest returns the item's body before its first "## " heading,
// without the frontmatter or tx:/# State records: the original request.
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
		if item.IsRecord(lines[i]) {
			continue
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

// finishParent moves a parent in state split whose children are all in
// completed/ there too (event done), with a summary of what landed.
// Problems are warnings, not failures: the parent just waits.
func (q queue) finishParent(path string) error {
	name := filepath.Base(path)
	kids := q.childrenOf(itemBase(name))
	if len(kids) == 0 {
		fmt.Fprintf(os.Stderr, "WARNING %s is in state split but has no children\n", name)
		return nil
	}
	var b strings.Builder
	for _, k := range kids {
		if filepath.Dir(k) != q.completed {
			return nil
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
	body := fmt.Sprintf("All %d steps have landed:\n\n%s", len(kids), b.String())
	if err := item.AppendSection(path, "Done", body); err != nil {
		fmt.Fprintf(os.Stderr, "WARNING %s: %v\n", name, err)
		return nil
	}
	if _, err := q.fire(path, "done"); err != nil {
		fmt.Fprintf(os.Stderr, "WARNING %s: %v\n", name, err)
		return nil
	}
	fmt.Printf("finished %s (all %d steps merged)\n", name, len(kids))
	return nil
}

// stuckChild returns the first child of a split parent that's in a blocked
// state, and that state, or "", "" if none is.
func (q queue) stuckChild(parentPath string) (string, string) {
	for _, k := range q.childrenOf(itemBase(parentPath)) {
		if filepath.Dir(k) == q.completed {
			continue
		}
		if s, err := q.itemState(k); err == nil && (s == "build-blocked" || s == "merge-blocked") {
			return itemBase(k), s
		}
	}
	return "", ""
}
