package postgres

import (
	"testing"

	"mantisbtmodern.local/pilot/internal/projects"
)

func TestIssueLifecycleControlsIncludesResolveAndClose(t *testing.T) {
	policy := projects.DefaultIssueWritePolicy()
	dev := projects.Developer
	controls := issueLifecycleControls(policy, "a1", issueWriteState{
		status:     "new",
		resolution: "open",
		role:       &dev,
		reporter:   "a1",
		revision:   1,
	})
	if controls == nil {
		t.Fatal("expected non-nil controls")
	}
	var hasResolve bool
	for _, opt := range controls.Options {
		if opt.Action == "resolve" {
			hasResolve = true
		}
	}
	if !hasResolve {
		t.Fatalf("expected resolve option on new issue, got %+v", controls.Options)
	}
	resolvedControls := issueLifecycleControls(policy, "a1", issueWriteState{
		status:     "resolved",
		resolution: "fixed",
		role:       &dev,
		reporter:   "a1",
		revision:   2,
	})
	var hasClose bool
	for _, opt := range resolvedControls.Options {
		if opt.Action == "close" {
			hasClose = true
		}
	}
	if !hasClose {
		t.Fatalf("expected close option on resolved issue, got %+v", resolvedControls.Options)
	}
}
