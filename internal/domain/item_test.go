package domain

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"orange/internal/workflow"
)

func TestStepsAndSplits(t *testing.T) {
	it := NewItem(uuid.New(), workflow.Default)
	parent := uuid.New()
	base := CreateItem{ID: it.ID, RepoID: uuid.New(), Number: 2, Slug: "s", Title: "t"}
	half := base
	half.Step = 1
	if _, err := it.HandleCommand(half); !errors.Is(err, ErrInvalid) {
		t.Errorf("a step without a parent: %v", err)
	}
	ok := base
	ok.Parent, ok.Step = parent, 1
	evs, err := it.HandleCommand(ok)
	if err != nil || evs[0].(ItemCreated).Parent != parent || evs[0].(ItemCreated).Step != 1 {
		t.Fatalf("%v %+v", err, evs)
	}
	if _, err := checkSection(Section{Kind: "split", Body: "x", Steps: []Step{{"a", "b"}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a one-step split: %v", err)
	}
	if _, err := checkSection(Section{Kind: "split", Body: "x", Steps: []Step{{"a", "b"}, {"c", ""}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a step with no request: %v", err)
	}
	if _, err := checkSection(Section{Kind: "split", Body: "x", Steps: []Step{{"a", "b"}, {"c", "d"}}}); err != nil {
		t.Error(err)
	}
}
