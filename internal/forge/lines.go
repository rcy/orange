package forge

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"orange/internal/gitutil"
	"orange/internal/service"
	"orange/internal/tangled"
)

// lineRef is how Tangled marks a comment on lines of a pull request: a
// link to them, such as
//
//	[`README.md:9-13`](<https://tangled.org/rcy.sh/test/pulls/8/0#file-README.md:R9-13>)
//
// naming the pull request (8), its round (0, the first), the file, the
// side of the diff (R the new version, L the old) and the lines.
var lineRef = regexp.MustCompile(`\[[^\]]*\]\(<?https?://[^\s)>]*/pulls/(\d+)/(\d+)#file-([^\s)>]+):([LR])(\d+)(?:-(\d+))?>?\)`)

// maxQuoted is the most lines quoted for one reference.
const maxQuoted = 60

// LineRef is one reference to lines of a pull request.
type LineRef struct {
	Pull, Round int
	Path        string
	New         bool // the new version (R); else the old (L)
	From, To    int
}

// ParseLineRefs finds the line references in a comment.
func ParseLineRefs(text string) []LineRef {
	var out []LineRef
	for _, m := range lineRef.FindAllStringSubmatch(text, -1) {
		pull, _ := strconv.Atoi(m[1])
		round, _ := strconv.Atoi(m[2])
		path, err := url.PathUnescape(m[3])
		if err != nil {
			path = m[3]
		}
		from, _ := strconv.Atoi(m[5])
		to := from
		if m[6] != "" {
			to, _ = strconv.Atoi(m[6])
		}
		if from < 1 || to < from {
			continue
		}
		out = append(out, LineRef{Pull: pull, Round: round, Path: path, New: m[4] == "R", From: from, To: to})
	}
	return out
}

// quoteLines puts the lines a comment on the item's pull request refers to
// before it, as they were in the round commented on, so whoever reads the
// note (the agent) sees what was meant. References it can't resolve are
// left as they are.
func (p *Poller) quoteLines(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, it service.Item, text string) string {
	refs := ParseLineRefs(text)
	if len(refs) == 0 || it.Pull == nil {
		return text
	}
	var patches []tangled.Patch
	var quotes []string
	for _, ref := range refs {
		if ref.Pull != tangled.Number(it.Pull.Ref) {
			continue
		}
		if patches == nil {
			var err error
			if patches, err = c.Patches(ctx, tr, it.Pull.Ref); err != nil {
				p.Log.Printf("%s#%d: reading the pull request's rounds: %v", r.Name, it.Number, err)
				return text
			}
		}
		if ref.Round >= len(patches) {
			continue
		}
		oid, side := patches[ref.Round].Head, "new"
		if !ref.New {
			oid, side = patches[ref.Round].Base, "old"
		}
		file, err := gitutil.Run(r.Dir, "show", oid+":"+ref.Path)
		if err != nil {
			continue // not fetched, or gone
		}
		lines := strings.Split(file, "\n")
		if ref.From > len(lines) {
			continue
		}
		to := min(ref.To, len(lines), ref.From+maxQuoted-1)
		var b strings.Builder
		what := fmt.Sprintf("line %d", ref.From)
		if ref.To > ref.From {
			what = fmt.Sprintf("lines %d-%d", ref.From, ref.To)
		}
		fmt.Fprintf(&b, "On `%s`, %s (%s version, round %d of the pull request):\n\n```\n", ref.Path, what, side, ref.Round+1)
		width := len(strconv.Itoa(to))
		for n := ref.From; n <= to; n++ {
			fmt.Fprintf(&b, "%*d  %s\n", width, n, lines[n-1])
		}
		if to < ref.To {
			fmt.Fprintf(&b, "… (%d more lines)\n", ref.To-to)
		}
		b.WriteString("```")
		quotes = append(quotes, b.String())
	}
	if len(quotes) == 0 {
		return text
	}
	return strings.Join(quotes, "\n\n") + "\n\n" + text
}
