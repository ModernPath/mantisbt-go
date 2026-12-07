package formatting

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const fixtureIssue = "/workspace?project=11111111-1111-4111-8111-111111111111&issue=22222222-2222-4222-8222-222222222222"

func TestMarkdownRunsIndependentLinkPolicies(t *testing.T) {
	source := "# Heading\n\n**bold** and *emphasis*\n\n- list\n\n" +
		"#702 and #703. https://example.invalid/path a@b.invalid [#702](https://existing.invalid/)\n\n" +
		"`#702 https://code.invalid/`\n\n```text\n#702 https://fenced.invalid/\n```\n\n" +
		"| Name | State |\n| --- | --- |\n| Fixture | Ready |\n"
	linked := Context{Markdown: true, AutoLinks: true, IssueLinks: true, References: map[int64]string{702: fixtureIssue}}
	got := string(Render(source, linked))
	for _, part := range []string{"<h1>Heading</h1>", "<strong>bold</strong>", "<em>emphasis</em>", "<li>list</li>",
		"<table>", "<td>Ready</td>", `href="https://example.invalid/path"`, `href="mailto:a@b.invalid"`,
		`<a href="https://existing.invalid/">#702</a>`, `<code>#702 https://code.invalid/</code>`,
		`<pre><code class="language-text">#702 https://fenced.invalid/`} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in %s", part, got)
		}
	}
	if strings.Count(got, "/workspace?") != 1 || strings.Contains(got, `href="https://code.invalid`) ||
		strings.Contains(got, `href="https://fenced.invalid`) {
		t.Fatalf("unsafe or nested linking = %s", got)
	}
	linked.AutoLinks = false
	withoutAuto := string(Render(source, linked))
	if strings.Contains(withoutAuto, `href="mailto:`) || strings.Contains(withoutAuto, `href="https://example.invalid/path"`) ||
		!strings.Contains(withoutAuto, "/workspace?") || !strings.Contains(withoutAuto, `href="https://existing.invalid/"`) {
		t.Fatalf("automatic link toggle blurred permissions = %s", withoutAuto)
	}
	linked.AutoLinks, linked.IssueLinks = true, false
	withoutIssues := string(Render(source, linked))
	if strings.Contains(withoutIssues, "/workspace?") || !strings.Contains(withoutIssues, `href="mailto:a@b.invalid"`) {
		t.Fatalf("issue link toggle blurred permissions = %s", withoutIssues)
	}
}

func TestPlainFormattingPreservesStoredText(t *testing.T) {
	source := "  **bold**\r\n\t#702 and https://example.invalid/ with `#702` <element>"
	plain := string(Render(source, Context{}))
	if plain != "  **bold**&#13;\n\t#702 and https://example.invalid/ with `#702` &lt;element&gt;" {
		t.Fatalf("plain = %q", plain)
	}
	linked := string(Render(source, Context{AutoLinks: true, IssueLinks: true, References: map[int64]string{702: fixtureIssue}}))
	if !strings.HasPrefix(linked, "  **bold**&#13;\n\t") || strings.Count(linked, "/workspace?") != 1 ||
		!strings.Contains(linked, `href="https://example.invalid/"`) || !strings.Contains(linked, "`#702` &lt;element&gt;") {
		t.Fatalf("linked plaintext = %q", linked)
	}
}

func TestRendererNeverProducesRemoteMediaOrUnsafeLinks(t *testing.T) {
	source := "Visible #10 #11 #12 [unsafe](javascript:alert%281%29) [encoded](javascript&#58;alert%281%29) " +
		"[ftp](ftp://example.invalid/dir) ![alt](https://images.invalid/pixel) " +
		"<img src=x onerror=alert(1)> <javascript:alert(1)> <https://angle.invalid/>"
	context := Context{Markdown: true, AutoLinks: true, IssueLinks: true,
		References: map[int64]string{10: "//other.invalid/path", 11: "/workspace?issue=bad", 12: fixtureIssue + "&return=bad"}}
	got := string(Render(source, context))
	if strings.Contains(got, "<img") || strings.Contains(got, "onerror") || strings.Contains(got, "/workspace?") ||
		strings.Count(got, `href=`) != 1 || !strings.Contains(got, `href="https://angle.invalid/"`) {
		t.Fatalf("unsafe Markdown output = %s", got)
	}
	context.AutoLinks = false
	if got := string(Render(source, context)); strings.Contains(got, `href=`) {
		t.Fatalf("automatic angle link bypassed disabled policy: %s", got)
	}
}

func TestReferenceIDsBoundedAndOutsideProtectedContexts(t *testing.T) {
	got := ReferenceIDs("#13 #13 (#14) #0 #90000000000000000000000 abc#15 #16abc ##17 `#18` [#19](https://existing.invalid/#20)",
		"https://bare.invalid/#21 \\#22 #23", "```text\n#24\n```\n\n#25")
	if !slices.Equal(got, []int64{13, 14, 23, 25}) {
		t.Fatalf("reference IDs = %v", got)
	}
	var input strings.Builder
	for index := 1; index <= 150; index++ {
		fmt.Fprintf(&input, " #%d", index)
	}
	got = ReferenceIDs(input.String())
	if len(got) != 64 || got[0] != 1 || got[63] != 64 {
		t.Fatalf("reference bound = %v", got)
	}
}

func TestMailtoSafetyAndExplicitLinkContext(t *testing.T) {
	context := Context{Markdown: true, AutoLinks: true}
	got := string(Render(`[injected](mailto:demo%0aBcc@example.invalid) [<https://inner.invalid/>](https://outer.invalid/) demo%0a@example.invalid`, context))
	if strings.Contains(got, `href="mailto:demo%0a`) || strings.Count(got, `href=`) != 2 ||
		strings.Contains(got, `href="https://inner.invalid/"`) || !strings.Contains(got, `href="mailto:demo%250a@example.invalid"`) {
		t.Fatalf("unsafe or nested link = %s", got)
	}
}
