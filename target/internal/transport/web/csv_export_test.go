package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// SR-361-0 criterion 8d235a78-af3c-4547-829e-c31776746aeb; TestCase 510f2c95-8857-43ea-acc9-63ef26c1e9b1.
func TestCSVExportHTTP(t *testing.T) {
	server, _, _ := verifyProjectSessions(t)

	req := httptest.NewRequest(http.MethodGet, "https://"+testAuthority+"/workspace/exports/issues.csv", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated CSV export, got %d", rec.Code)
	}
}
