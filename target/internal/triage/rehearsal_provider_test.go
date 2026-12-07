package triage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProviderEvidenceRedactsAndBounds(t *testing.T) {
	input := Evidence{
		Ref:     IssueRef{ID: "private-id", ProjectID: "private-project", Revision: "private-revision"},
		Summary: "  **Checkout** \x00 times out alice@example.invalid https://host.invalid/secret <code>raw secret</code> #701\u202e",
		Description: "Gateway delays `token-secret` [internal](https://internal.invalid/secret)\n\n" +
			"```sh\nsecret inside block\n```\n\n" + strings.Repeat("界", 1200),
	}
	got := makeProviderEvidence("opaque-candidate", input)
	if got.Token != "opaque-candidate" || got.Summary != "Checkout times out" ||
		!strings.HasPrefix(got.Description, "Gateway delays ") || utf8.RuneCountInString(got.Description) != 1000 {
		t.Fatalf("evidence summary = %q; description prefix/length = %.33q/%d", got.Summary, got.Description, utf8.RuneCountInString(got.Description))
	}
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"private-id", "private-project", "private-revision", "example.invalid", "secret", "internal", "#701", "<code>", "\u202e"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Errorf("supplied evidence retained %q", forbidden)
		}
	}
	got = makeProviderEvidence("", Evidence{Summary: strings.Repeat("界", 240), Description: "&lt;pre&gt;hide-me&lt;/pre&gt; www.host.invalid/path"})
	if utf8.RuneCountInString(got.Summary) != 200 || got.Description != "" || got.Token != "" {
		t.Fatalf("bounded source = %+v", got)
	}
}

func TestParseProviderOutcomeRequiresExactDisjointObjects(t *testing.T) {
	for _, c := range []struct{ input, kind, token, reason string }{
		{`{"kind":"no_match"}`, "no_match", "", ""},
		{`{"reason":"similar_failure","token":"token_1-A","kind":"duplicate"}`, "duplicate", "token_1-A", "similar_failure"},
	} {
		kind, token, reason, err := parseProviderOutcome([]byte(c.input))
		if err != nil || kind != c.kind || token != c.token || reason != c.reason {
			t.Fatalf("%s parsed as %q %q %q, %v", c.input, kind, token, reason, err)
		}
	}
	for _, input := range []string{
		``, `[]`, `null`, `{}`, `{"kind":"no_match","token":"x"}`, `{"kind":"no_match","reason":"similar_failure"}`,
		`{"kind":"duplicate","token":"t"}`, `{"kind":"duplicate","reason":"similar_failure"}`,
		`{"kind":"duplicate","token":"","reason":"similar_failure"}`, `{"kind":"duplicate","token":"a b","reason":"similar_failure"}`,
		`{"kind":"duplicate","token":"x","reason":"free_text"}`, `{"kind":"duplicate","token":null,"reason":"similar_failure"}`,
		`{"kind":"duplicate","token":{"value":"x"},"reason":"similar_failure"}`, `{"kind":false}`,
		`{"kind":"no_match","kind":"no_match"}`, `{"kind":"no_match","\u006bind":"no_match"}`,
		`{"kind":"no_match","details":"secret"}`, `{"kind":"no_match"} {"kind":"no_match"}`, `{"kind":"no_match"} garbage`,
		strings.Repeat(" ", 4096) + `{"kind":"no_match"}`,
	} {
		kind, result, reason, err := parseProviderOutcome([]byte(input))
		if !errors.Is(err, ErrProvider) || kind != "" || result != "" || reason != "" {
			t.Fatalf("invalid reply %.90q parsed as %q %q %q, %v", input, kind, result, reason, err)
		}
	}
}

func TestDeterministicProviderRequiresClearOverlap(t *testing.T) {
	provider := DeterministicProvider{}
	source := ProviderEvidence{Summary: "Checkout gateway timeout", Description: "Payment retry loops after the latest deploy"}
	strong := ProviderEvidence{Token: "strong-token", Summary: "Checkout gateway timeout after latest deploy", Description: "Payment retry loop"}
	weak := ProviderEvidence{Token: "weak-token", Summary: "Gateway dashboard", Description: "Charts display the checkouts"}
	for _, c := range []struct {
		candidates  []ProviderEvidence
		kind, token string
	}{
		{[]ProviderEvidence{weak, strong}, "duplicate", "strong-token"},
		{[]ProviderEvidence{weak}, "no_match", ""},
		{[]ProviderEvidence{strong, {Token: "second-token", Summary: strong.Summary, Description: strong.Description}}, "no_match", ""},
	} {
		response, err := provider.Review(context.Background(), ProviderRequest{Source: source, Candidates: c.candidates})
		if err != nil {
			t.Fatal(err)
		}
		kind, token, reason, err := parseProviderOutcome(response)
		if err != nil || kind != c.kind || token != c.token || (kind == "duplicate" && reason != "similar_failure") {
			t.Fatalf("local provider returned %s / %v", response, err)
		}
	}
}
