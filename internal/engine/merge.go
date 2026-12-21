package engine

import (
	"fmt"
	"os"
	"strings"

	"orange/internal/domain"
	"orange/internal/gitutil"
	"orange/internal/service"
	"orange/internal/workflow"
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
			// Still in review: does it still merge cleanly?
			files, err := gitutil.Conflicts(repo.Dir, "origin/"+base, it.Branch.HeadSHA)
			if err != nil {
				e.log.Printf("%s#%d: checking for conflicts: %v", it.Repo, it.Number, err)
			} else if len(files) > 0 {
				if err := e.conflicted(it, repo, files); err != nil {
					e.log.Printf("%s#%d: moving to merge-conflict: %v", it.Repo, it.Number, err)
				} else {
					e.log.Printf("%s#%d: %s no longer merges cleanly into %s; resolving it", it.Repo, it.Number, it.Branch.Name, base)
				}
			}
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

// abandoned reports whether the item has been abandoned (since the engine
// last looked: someone gave up on it while an agent was working on it).
func (e *Engine) abandoned(it service.Item) bool {
	cur, err := e.svc.ItemByID(it.ID)
	return err == nil && cur.State == workflow.Abandoned
}

// cleanupAbandoned removes what abandoned items left behind (their
// worktree, and their branch here and on the remote), once: it records a
// cleanup section, and skips items that have one.
func (e *Engine) cleanupAbandoned(fetched map[string]bool) {
	for _, it := range e.svc.Items(service.Filter{State: workflow.Abandoned}) {
		if hasSection(it, "cleanup") {
			continue
		}
		repo, err := e.svc.Repo(it.Repo)
		if err != nil {
			continue
		}
		wt := e.worktreeFor(it)
		_, statErr := os.Stat(wt)
		if statErr != nil && it.Branch == nil {
			continue // nothing was ever made for it
		}
		if !fetched[repo.Name] {
			if err := gitutil.Fetch(repo.Dir); err != nil {
				e.log.Printf("%s: fetching: %v", repo.Name, err)
				continue
			}
			fetched[repo.Name] = true
		}
		head := ""
		if it.Branch != nil {
			head = it.Branch.HeadSHA
		}
		notes := gitutil.Cleanup(repo.Dir, wt, branchFor(it), head)
		if _, err := e.svc.AppendSection(it.Repo, it.Number, domain.Section{Kind: "cleanup", Heading: "Cleaned up", Body: strings.Join(notes, "\n")}, e.actor); err != nil {
			e.log.Printf("%s#%d: recording the cleanup: %v", it.Repo, it.Number, err)
			continue
		}
		e.log.Printf("%s#%d: abandoned; cleaned up", it.Repo, it.Number)
	}
}

func hasSection(it service.Item, kind string) bool {
	for _, s := range it.Sections {
		if s.Kind == kind {
			return true
		}
	}
	return false
}
