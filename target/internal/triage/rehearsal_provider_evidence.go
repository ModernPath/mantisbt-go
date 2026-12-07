package triage

import (
	"html"
	"regexp"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	goldtext "github.com/yuin/goldmark/text"
)

const (
	providerSummaryLimit     = 200
	providerDescriptionLimit = 1000
)

var (
	providerMarkdown = goldmark.New()
	providerURLs     = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|www\.|mailto:|//)[^\s<>` + "`" + `"']+`)
	providerEmails   = regexp.MustCompile(`(?i)[\p{L}\p{N}._%+!#$&'*-]+@[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)*`)
	providerIDs      = regexp.MustCompile(`(?i)\b[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\b|#[0-9]+`)
	providerHTMLCode = regexp.MustCompile(`(?i)<\s*(/?)\s*(code|pre|script|style)\b[^>]*>`)
)

func makeProviderEvidence(token string, issue Evidence) ProviderEvidence {
	summary := removeEvidenceIdentifiers(issue.Summary, issue.Ref)
	description := removeEvidenceIdentifiers(issue.Description, issue.Ref)
	return ProviderEvidence{
		Token:       token,
		Summary:     providerPlainText(summary, providerSummaryLimit),
		Description: providerPlainText(description, providerDescriptionLimit),
	}
}

func removeEvidenceIdentifiers(source string, ref IssueRef) string {
	for _, identifier := range []string{ref.ID, ref.ProjectID, ref.Revision} {
		if len(identifier) >= 8 {
			source = strings.ReplaceAll(source, identifier, " ")
		}
	}
	return source
}

func providerPlainText(value string, limit int) string {
	value = html.UnescapeString(strings.ToValidUTF8(value, " "))
	value = strings.Map(func(r rune) rune {
		if r != '\n' && r != '\r' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return ' '
		}
		return r
	}, value)
	value = withoutProviderHTMLCode(value)
	source := []byte(value)
	masked := maskProviderText(value)
	document := providerMarkdown.Parser().Parse(goldtext.NewReader(source))
	var visible strings.Builder
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node.Kind() {
		case ast.KindLink, ast.KindAutoLink, ast.KindImage, ast.KindCodeSpan, ast.KindCodeBlock,
			ast.KindFencedCodeBlock, ast.KindHTMLBlock, ast.KindRawHTML:
			visible.WriteByte(' ')
			return ast.WalkSkipChildren, nil
		case ast.KindText:
			segment := node.(*ast.Text).Segment
			visible.Write(segment.Value(masked))
			visible.WriteByte(' ')
		case ast.KindString:
			visible.Write(node.(*ast.String).Value)
			visible.WriteByte(' ')
		}
		return ast.WalkContinue, nil
	})
	plain := strings.Join(strings.Fields(redactProviderText(visible.String())), " ")
	for offset := range plain {
		if limit == 0 {
			return strings.TrimSpace(plain[:offset])
		}
		limit--
	}
	return plain
}

// Match sensitive spans without modifying the Markdown syntax that identifies protected nodes.
func maskProviderText(value string) []byte {
	masked := []byte(value)
	for _, pattern := range []*regexp.Regexp{providerURLs, providerEmails, providerIDs} {
		for _, span := range pattern.FindAllStringIndex(value, -1) {
			for offset := span[0]; offset < span[1]; offset++ {
				masked[offset] = ' '
			}
		}
	}
	return masked
}

func redactProviderText(value string) string {
	value = providerURLs.ReplaceAllString(value, " ")
	value = providerEmails.ReplaceAllString(value, " ")
	return providerIDs.ReplaceAllString(value, " ")
}

// Markdown raw inline HTML can surround sensitive code without burying it in an AST code node.
func withoutProviderHTMLCode(value string) string {
	matches := providerHTMLCode.FindAllStringSubmatchIndex(value, -1)
	if len(matches) == 0 {
		return value
	}
	var plain strings.Builder
	var open []string
	offset := 0
	for _, match := range matches {
		if len(open) == 0 {
			plain.WriteString(value[offset:match[0]])
			plain.WriteByte(' ')
		}
		tag := strings.ToLower(value[match[4]:match[5]])
		if match[2] != match[3] {
			if len(open) > 0 && open[len(open)-1] == tag {
				open = open[:len(open)-1]
			}
		} else if !strings.HasSuffix(value[match[0]:match[1]], "/>") {
			open = append(open, tag)
		}
		offset = match[1]
	}
	if len(open) == 0 {
		plain.WriteString(value[offset:])
	}
	return plain.String()
}
