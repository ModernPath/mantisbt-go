// Package formatting renders stored issue text without changing its source.
package formatting

import (
	"bytes"
	"html"
	"html/template"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	goldtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const referenceLimit = 64

type Context struct {
	Markdown   bool
	AutoLinks  bool
	IssueLinks bool
	References map[int64]string
}

var syntax = goldmark.New(goldmark.WithExtensions(extension.Table))

// ReferenceIDs gathers at most 64 distinct positive issue references in source order.
func ReferenceIDs(texts ...string) []int64 {
	var ids []int64
	seen := make(map[int64]bool)
	for _, source := range texts {
		visitText([]byte(source), func(start, end int) bool {
			return visitTokens(source[start:end], func(item token) bool {
				if item.reference != 0 && !seen[item.reference] {
					seen[item.reference] = true
					ids = append(ids, item.reference)
				}
				return len(ids) < referenceLimit
			})
		})
		if len(ids) == referenceLimit {
			break
		}
	}
	return ids
}

// Render escapes plaintext and limits Markdown to the safe renderers and link targets below.
func Render(source string, context Context) template.HTML {
	if !context.Markdown {
		return template.HTML(renderPlain(source, context))
	}
	markdown := goldmark.New(goldmark.WithExtensions(extension.Table), goldmark.WithRendererOptions(
		renderer.WithNodeRenderers(util.Prioritized(markdownLinks{context: context}, 100)),
	))
	var output bytes.Buffer
	if err := markdown.Convert([]byte(source), &output); err != nil {
		return template.HTML(escapePlain(source))
	}
	return template.HTML(output.String())
}

func renderPlain(source string, context Context) string {
	if !context.AutoLinks && !context.IssueLinks {
		return escapePlain(source)
	}
	var output strings.Builder
	written := 0
	visitText([]byte(source), func(start, end int) bool {
		return visitTokens(source[start:end], func(item token) bool {
			text := source[start+item.start : start+item.end]
			if href := context.target(item, text); href != "" {
				output.WriteString(escapePlain(source[written : start+item.start]))
				output.WriteString(anchor(href, text))
				written = start + item.end
			}
			return true
		})
	})
	output.WriteString(escapePlain(source[written:]))
	return output.String()
}

func escapePlain(source string) string {
	return strings.ReplaceAll(html.EscapeString(source), "\r", "&#13;")
}

// Use parsed text ranges to protect code and explicit links without changing the plain source.
func visitText(source []byte, visit func(start, end int) bool) {
	document := syntax.Parser().Parse(goldtext.NewReader(source))
	_ = ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node.Kind() {
		case ast.KindLink, ast.KindImage, ast.KindCodeSpan, ast.KindCodeBlock, ast.KindFencedCodeBlock:
			return ast.WalkSkipChildren, nil
		case ast.KindText:
			item := node.(*ast.Text)
			if !item.IsRaw() && !visit(item.Segment.Start, item.Segment.Stop) {
				return ast.WalkStop, nil
			}
		}
		return ast.WalkContinue, nil
	})
}

func parseReference(value string) int64 {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func anchor(href, text string) string {
	return `<a href="` + html.EscapeString(href) + `">` + html.EscapeString(text) + `</a>`
}
