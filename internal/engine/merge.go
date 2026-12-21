package engine

import (
	"fmt"
	"strings"

	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/service"
)

// checkMerges looks at each item in code-review whose branch orange pushed,
// and if the work has landed on origin/<base> (merged, or applied as a
// squash or patch: see gitutil.IsMerged), fires merged with a note, and
// cleans up the worktree and branches. fetched lists repos already fetched
// this step.
func (e *Engine) checkMerges(fetched map[string]bool) {
	for _, it := range e.svc.Items(service.Filter{State: "code-review"}) {
		if it.Branch == nil || it.Branch.BaseSHA == "" {
			continue // nothing pushed by orange to look for
		}
		repo, err := e.svc.Repo(it.Repo)
		if err != nil {
			continue
		}
		if !fetched[repo.Name] {
			if err := gitutil.Fetch(repo.Dir); err != nil {
				e.log.Printf("%s: fetching: %v", repo.Name, err)
				continue
			}
			fetched[repo.Name] = true
		}
		base := baseOf(it, repo)
		landed, how, err := gitutil.IsMerged(repo.Dir, it.Branch.HeadSHA, it.Branch.BaseSHA, "origin/"+base)
		if err != nil {
			e.log.Printf("%s#%d: checking for a merge: %v", it.Repo, it.Number, err)
			continue
		}
		if !landed {
			continue
		}
		notes := gitutil.Cleanup(repo.Dir, e.worktreeFor(it), it.Branch.Name, it.Branch.HeadSHA)
		way := map[string]string{
			"merged":  "merged (its commits are on the base)",
			"applied": "applied (squashed, rebased or applied as a patch: every file it changed now matches)",
		}[how]
		body := fmt.Sprintf("`%s` (at `%s`) has landed on `%s`: %s.\n\n%s", it.Branch.Name, shortSHA(it.Branch.HeadSHA), base, way, strings.Join(notes, "\n"))
		if _, err := e.svc.Fire(it.Repo, it.Number, "merged", e.actor, "code-review", &domain.Section{Kind: "merged", Heading: "Merged", Body: body}); err != nil {
			e.log.Printf("%s#%d: recording the merge: %v", it.Repo, it.Number, err)
			continue
		}
		e.log.Printf("%s#%d: %s landed on %s (%s); done", it.Repo, it.Number, it.Branch.Name, base, how)
	}
}
