package item

import "testing"

func TestSquashMessage(t *testing.T) {
	p := writeItem(t, `---
repo: /x
---
Request.

## Implemented (2026-12-15 00:10)

First run summary.

Commit message: old subject

## Feedback

more please

## Implemented (2026-12-15 01:00)

Removed the kinfonet handler and its colly dependency, and dropped the
readme row for !k. All tests pass.

Commit message: kinfonet: remove !k krishnamurti quote handler

Committed `+"`abc123`"+` on branch.
`)
	got := SquashMessage(p, "ANN-1-remove-k.md", "ann-1-remove-k")
	want := `kinfonet: remove !k krishnamurti quote handler

Removed the kinfonet handler and its colly dependency, and dropped the
readme row for !k. All tests pass.

Orange-Item: ANN-1-remove-k
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}

	none := writeItem(t, "---\nrepo: /x\n---\nno notes\n")
	if got := SquashMessage(none, "x.md", "x"); got != "orange: x\n\nOrange-Item: x\n" {
		t.Fatalf("fallback: got %q", got)
	}
}

func TestSplitRoundTrip(t *testing.T) {
	steps := []Step{
		{"Extract the Store interface", "Introduce a Store interface.\n\nKeep behavior the same."},
		{"Move callers to Store", "Switch every caller to the interface."},
	}
	p := writeItem(t, "---\nrepo: /x\n---\nBig refactor.\n\n## Split (2026-12-15 10:00)\n\n"+
		FormatSplit("Too big for one change.", steps)+"\n")
	if k := LatestPlanKind(p); k != "split" {
		t.Fatalf("LatestPlanKind = %q", k)
	}
	got, err := ParseSteps(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != steps[0] || got[1] != steps[1] {
		t.Fatalf("got %+v", got)
	}
}

func TestParseStepsHandEdited(t *testing.T) {
	// Reordered by hand, a heading without "Step N:", and a later section.
	p := writeItem(t, `---
repo: /x
---
Job.

## Split (2026-12-15 10:00)

Reason.

### Step 2: Second, now first

Do B.

### Just a title

Do A.

/done

tx: done

# State plan-review 2026-12-16 01:34

## Feedback

ok
`)
	got, err := ParseSteps(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Title != "Second, now first" || got[1].Title != "Just a title" || got[1].Request != "Do A." {
		t.Fatalf("got %+v", got)
	}
}

func TestLatestPlanKindAndRequest(t *testing.T) {
	p := writeItem(t, "---\nrepo: /x\nstate: plan\n---\nThe request.\n\nMore.\n\nstate: draft\ntx: start\nstate: plan\n\ntx: start\n\n# State plan 2026-12-16 01:34\n\n## Split (1)\n\nr\n\n## Feedback\n\nno\n\n## Plan (2)\n\nplan\n")
	if k := LatestPlanKind(p); k != "plan" {
		t.Fatalf("LatestPlanKind = %q, want plan (latest wins)", k)
	}
	if r := Request(p); r != "The request.\n\nMore." {
		t.Fatalf("Request = %q", r)
	}
	if _, err := ParseSteps(writeItem(t, "## Split (1)\n\nr\n\n### Only one\n\nx\n")); err == nil {
		t.Fatal("one step: want error")
	}
}

func TestRequestDropsSlashEvents(t *testing.T) {
	p := writeItem(t, "---\nrepo: /x\n---\nThe request.\n/usr/bin/env\n\n/start\n\n# State plan 2026-12-16 01:34\n\n## Plan (2)\n\nplan\n")
	if r := Request(p); r != "The request.\n/usr/bin/env" {
		t.Fatalf("Request = %q", r)
	}
}
