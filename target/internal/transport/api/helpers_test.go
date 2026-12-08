package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/projects"
)

type helperTokens struct{}

func (helperTokens) Authenticate(context.Context, string) (identity.Principal, error) {
	return identity.Principal{Token: identity.Token{OwnerID: "owner"}}, nil
}

func (helperTokens) Create(context.Context, identity.CreateRequest) (identity.Issued, error) {
	panic("unexpected token creation")
}

func (helperTokens) Revoke(context.Context, string, string) (identity.Token, error) {
	panic("unexpected token revocation")
}

func nativeHelperRequest(method, target string) *http.Request {
	request := httptest.NewRequest(method, "https://native.test"+target, nil)
	request.Header.Set("Authorization", "Bearer fixture")
	return request
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestNativeAPIUnknownRouteAndMethod.
func TestNativeUnknownAndUnsupportedMethodsUseStableCodes(t *testing.T) {
	server := New(helperTokens{}, nil, "native.test")
	for _, example := range []struct {
		path, code, allow string
		status            int
	}{
		{"/api/v1/no-such-route", "not_found", "", 404},
		{ownTokenPath, "method_not_allowed", "POST", 405},
	} {
		w := httptest.NewRecorder()
		server.ServeHTTP(w, nativeHelperRequest("GET", example.path))
		var body map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body) != 2 || body["code"] != example.code || body["message"] == "" ||
			w.Code != example.status || w.Header().Get("Allow") != example.allow {
			t.Errorf("GET %s = status %d, Allow %q, body %s", example.path, w.Code, w.Header().Get("Allow"), w.Body.String())
		}
	}
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestNativeAPIUnknownRouteAndMethod.
func TestNativeHandleScopesOnlyAtApplicationCall(t *testing.T) {
	server := New(helperTokens{}, nil, "native.test")
	handled := 0
	handler := func(w http.ResponseWriter, r *http.Request, principal identity.Principal) {
		handled++
		if principal.Token.OwnerID != "owner" || r.PathValue("id") != "example" {
			t.Errorf("unexpected handler context: owner=%q id=%q", principal.Token.OwnerID, r.PathValue("id"))
		}
		w.WriteHeader(http.StatusNoContent)
	}
	server.Handle(http.MethodPost, "/api/v1/sample/{id}", handler)
	server.Handle(http.MethodGet, "/api/v1/sample/{id}", handler)
	for _, example := range []struct {
		method, path, allow string
		status              int
	}{
		{"GET", "/api/v1/sample/example", "", 204},
		{"HEAD", "/api/v1/sample/example", "POST, GET", 405},
		{"GET", "/api/v1/sample/example/", "", 404},
		{"GET", "/api/v1/sample//example", "", 404},
		{"GET", "/api/v1/missing", "", 404},
	} {
		w := httptest.NewRecorder()
		server.ServeHTTP(w, nativeHelperRequest(example.method, example.path))
		if w.Code != example.status || w.Header().Get("Allow") != example.allow || w.Header().Get("Location") != "" {
			t.Errorf("%s %s = status %d, headers %v", example.method, example.path, w.Code, w.Header())
		}
	}
	request := nativeHelperRequest("GET", "/api/v1/missing")
	request.Header.Del("Authorization")
	w := httptest.NewRecorder()
	server.ServeHTTP(w, request)
	if w.Code != 401 || handled != 1 {
		t.Fatalf("routing must follow authentication: status=%d handled=%d", w.Code, handled)
	}
}

type helperScope struct{ result error }

func (s helperScope) Authorize(context.Context, identity.Token, identity.Operation, string) error {
	return s.result
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestNativeAPIErrorEnvelopeCodes.
func TestNativeAuthorizeStructuredRefusals(t *testing.T) {
	for _, example := range []struct {
		result error
		status int
		code   string
		header string
	}{
		{projects.ErrUnavailable, 404, "not_found", ""},
		{identity.ErrInsufficientScope, 403, "insufficient_scope", `Bearer error="insufficient_scope"`},
		{errors.New("fixture internal store error"), 503, "unavailable", ""},
	} {
		server := New(helperTokens{}, helperScope{example.result}, "native.test")
		w := httptest.NewRecorder()
		allowed := server.Authorize(t.Context(), w, identity.Principal{}, "issue-read", "project")
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || allowed || w.Code != example.status || w.Header().Get("WWW-Authenticate") != example.header || body["code"] != example.code || body["fields"] != nil || len(body) != 2 ||
			w.Header().Get("Content-Type") != "application/json" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("scope %v dispatched=%t status=%d headers=%v body=%s", example.result, allowed, w.Code, w.Header(), w.Body.String())
		}
	}
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestParsePage.
func TestNativeParsePage(t *testing.T) {
	for _, example := range []struct {
		query, errorField string
		page              Page
	}{
		{"", "", Page{Number: 1, PerPage: 50}},
		{"?page=2&per_page=250", "", Page{Number: 2, PerPage: 250}},
		{"?page=0", "page", Page{}},
		{"?page=2.5", "page", Page{}},
		{"?page=3&page=2", "page", Page{}},
		{"?per_page=0", "per_page", Page{}},
		{"?per_page=251", "per_page", Page{}},
		{"?per_page=abc", "per_page", Page{}},
		{"?page=9223372036854775807&per_page=250", "", Page{Number: 9223372036854775807, PerPage: 250}}, // SR-393 c:8218a5ee: an integer page >= 1 is valid
	} {
		page, err := ParsePage(nativeHelperRequest("GET", "/api/v1/issues"+example.query))
		var invalid PageError
		if page != example.page || (example.errorField == "" && err != nil) ||
			(example.errorField != "" && (!errors.As(err, &invalid) || invalid.Field != example.errorField)) {
			t.Errorf("query %q returned %+v %v, want %+v/%q", example.query, page, err, example.page, example.errorField)
		}
		if example.errorField != "" && err != nil {
			w := httptest.NewRecorder()
			WriteError(w, nil, http.StatusBadRequest, "validation_failed", err.Error(), []string{invalid.Field})
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"fields":["`+example.errorField+`"]`) {
				t.Errorf("query %q did not expose its invalid field: %d %s", example.query, w.Code, w.Body.String())
			}
		}
	}
}

// Regression check (sprint commits c2b74b6/3b1dd80) beside the Epic 967 test TestWritePage.
func TestNativeWritePagePreservesQueryAndEmptySlice(t *testing.T) {
	for _, example := range []struct {
		query, want string
		items       []int
		page        Page
		next        bool
	}{
		{"", `{"items":[2,4],"page":1,"per_page":50,"links":{"self":"/api/v1/issues?page=1&per_page=50","next":"/api/v1/issues?page=2&per_page=50"}}`, []int{2, 4}, Page{1, 50}, true},
		{"?tag=x&tag=y&status=Resolved+today&page=70&per_page=6", `{"items":[],"page":70,"per_page":6,"links":{"self":"/api/v1/issues?page=70&per_page=6&status=Resolved+today&tag=x&tag=y","prev":"/api/v1/issues?page=69&per_page=6&status=Resolved+today&tag=x&tag=y"}}`, nil, Page{70, 6}, false},
	} {
		w := httptest.NewRecorder()
		r := nativeHelperRequest("GET", "/api/v1/issues"+example.query)
		WritePage(w, r, example.items, example.page, example.next)
		var actual, want any
		if err := json.Unmarshal(w.Body.Bytes(), &actual); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(example.want), &want); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || !reflect.DeepEqual(actual, want) {
			t.Errorf("query %q returned HTTP %d %s, want %s", example.query, w.Code, w.Body.String(), example.want)
		}
	}
}
