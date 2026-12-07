package web

import (
	"html/template"

	"mantisbtmodern.local/pilot/internal/formatting"
)

func activeTextFormatting(profile *formatting.Context) *formatting.Context {
	if profile == nil || (!profile.Markdown && !profile.AutoLinks && !profile.IssueLinks) {
		return nil
	}
	return profile
}

func renderRehearsalText(text string, profile *formatting.Context) template.HTML {
	return formatting.Render(text, *profile)
}
