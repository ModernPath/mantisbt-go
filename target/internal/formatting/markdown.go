package formatting

import (
	"html"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	goldhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
)

type markdownLinks struct{ context Context }

func (r markdownLinks) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindText, r.renderText)
	reg.Register(ast.KindAutoLink, r.renderAutoLink)
	reg.Register(ast.KindLink, r.renderLink)
	reg.Register(ast.KindImage, r.renderImage)
}

func (r markdownLinks) renderText(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	item := node.(*ast.Text)
	value := item.Segment.Value(source)
	if item.IsRaw() {
		goldhtml.DefaultWriter.RawWrite(w, value)
		return ast.WalkContinue, nil
	}
	position := 0
	if (r.context.AutoLinks || r.context.IssueLinks) && !protectedInline(node) {
		visitTokens(string(value), func(item token) bool {
			text := string(value[item.start:item.end])
			if href := r.context.target(item, text); href != "" {
				goldhtml.DefaultWriter.Write(w, value[position:item.start])
				_, _ = w.WriteString(anchor(href, text))
				position = item.end
			}
			return true
		})
	}
	goldhtml.DefaultWriter.Write(w, value[position:])
	if item.HardLineBreak() {
		_, _ = w.WriteString("<br>\n")
	} else if item.SoftLineBreak() {
		_ = w.WriteByte('\n')
	}
	return ast.WalkContinue, nil
}

func protectedInline(node ast.Node) bool {
	for parent := node.Parent(); parent != nil; parent = parent.Parent() {
		switch parent.Kind() {
		case ast.KindLink, ast.KindImage, ast.KindCodeSpan:
			return true
		}
	}
	return false
}

func (r markdownLinks) renderAutoLink(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		link := node.(*ast.AutoLink)
		label := string(link.Label(source))
		href := string(util.URLEscape(link.URL(source), false))
		if link.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(href), "mailto:") {
			href = "mailto:" + href
		}
		if safe := externalLink(href); r.context.AutoLinks && safe != "" && !protectedInline(node) {
			_, _ = w.WriteString(anchor(safe, label))
		} else {
			_, _ = w.WriteString(html.EscapeString(label))
		}
	}
	return ast.WalkContinue, nil
}

func (r markdownLinks) renderLink(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	link := node.(*ast.Link)
	if href := externalLink(string(util.URLEscape(link.Destination, true))); href != "" {
		if entering {
			_, _ = w.WriteString(`<a href="` + html.EscapeString(href) + `">`)
		} else {
			_, _ = w.WriteString("</a>")
		}
	}
	return ast.WalkContinue, nil
}

func (r markdownLinks) renderImage(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	_ = ast.Walk(node, func(child ast.Node, enters bool) (ast.WalkStatus, error) {
		if enters {
			if text, ok := child.(*ast.Text); ok {
				goldhtml.DefaultWriter.Write(w, text.Segment.Value(source))
			}
		}
		return ast.WalkContinue, nil
	})
	return ast.WalkSkipChildren, nil
}
