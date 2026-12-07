package web

import (
	"net/http"
	"testing"
)

func TestAttachmentRemovalConfirmationRoute(t *testing.T) {
	server, _, _ := verifyProjectSessions(t)
	route := issueDetailPath + uploadIssueA + "/attachments/94640000-0000-4000-8000-000000000001/removal-confirmation"
	response := visit(server, http.MethodGet, route, "", "", func(r *http.Request) {
		r.RequestURI = route
	})
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("normal attachment removal confirmation without session = %d, want 401", response.Code)
	}
}
