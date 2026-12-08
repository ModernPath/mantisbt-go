package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"mantisbtmodern.local/pilot/internal/transport/api"
)

func parsePage(t *testing.T, query string) (*httptest.ResponseRecorder, api.Page, bool) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "https://pilot.test:8443/api/v1/things?"+query, nil)
	w := httptest.NewRecorder()
	page, err := api.ParsePage(r)
	if err != nil {
		api.RefusePage(w, r, err)
		return w, page, false
	}
	return w, page, true
}

// TestCase 4ca4b566-c933-44b3-95af-0331a715c736
func TestParsePage(t *testing.T) {
	// SR-393 c:8218a5ee page defaults to 1 and per_page to 50.
	for query, want := range map[string]api.Page{
		"":                              {Number: 1, PerPage: 50},
		"page=3":                        {Number: 3, PerPage: 50},
		"per_page=1":                    {Number: 1, PerPage: 1},
		"per_page=250&page=2":           {Number: 2, PerPage: 250},
		"page=9223372036854775807":      {Number: 9223372036854775807, PerPage: 50},
		"other=x&page=1&per_page=50":    {Number: 1, PerPage: 50},
		"per_page=0010":                 {Number: 1, PerPage: 10},
		"page=4&per_page=25&filter=abc": {Number: 4, PerPage: 25},
	} {
		w, page, ok := parsePage(t, query)
		if !ok || page != want {
			t.Fatalf("ParsePage(%q) = %+v ok=%t %q; want %+v", query, page, ok, w.Body.String(), want)
		}
	}
	// SR-393 c:8218a5ee a page below 1, a per_page outside 1..250 or a non-integer value is 400
	// validation_failed naming the field in fields.
	for query, fields := range map[string][]string{
		"page=0":                      {"page"},
		"page=-1":                     {"page"},
		"page=abc":                    {"page"},
		"page=":                       {"page"},
		"page=1.5":                    {"page"},
		"page=99999999999999999999":   {"page"},
		"per_page=0":                  {"per_page"},
		"per_page=251":                {"per_page"},
		"per_page=-5":                 {"per_page"},
		"per_page=ten":                {"per_page"},
		"page=0&per_page=251":         {"page"},
		"page=x&per_page=50&other=ok": {"page"},
	} {
		w, _, ok := parsePage(t, query)
		if ok {
			t.Fatalf("ParsePage(%q) accepted", query)
		}
		expectEnvelope(t, w, http.StatusBadRequest, "validation_failed", fields, "ParsePage "+query)
	}
}

type pageBody struct {
	Items   []string          `json:"items"`
	Page    int               `json:"page"`
	PerPage int               `json:"per_page"`
	Links   map[string]string `json:"links"`
}

func writePage(t *testing.T, target string, items []string, page api.Page, hasNext bool) (*httptest.ResponseRecorder, pageBody) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	api.WritePage(w, r, items, page, hasNext)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &keys); err != nil {
		t.Fatalf("WritePage body %q: %v", w.Body.String(), err)
	}
	got := make([]string, 0, len(keys))
	for key := range keys {
		got = append(got, key)
	}
	slices.Sort(got)
	// SR-393 c:42d792ad a page is {"items","page","per_page","links"}.
	if !slices.Equal(got, []string{"items", "links", "page", "per_page"}) {
		t.Fatalf("page keys %v; want items, links, page, per_page", got)
	}
	var body pageBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return w, body
}

// TestCase 43926dc9-149e-4962-9bfa-16619e2a91f5
func TestWritePage(t *testing.T) {
	const base = "https://pilot.test:8443"
	// SR-393 c:42d792ad first page with a following item: self and next, no prev; defaults shown.
	w, body := writePage(t, base+"/api/v1/things", []string{"a", "b"}, api.Page{Number: 1, PerPage: 50}, true)
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("WritePage %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	if !slices.Equal(body.Items, []string{"a", "b"}) || body.Page != 1 || body.PerPage != 50 {
		t.Fatalf("first page %+v", body)
	}
	if body.Links["self"] != "/api/v1/things?page=1&per_page=50" || body.Links["next"] != "/api/v1/things?page=2&per_page=50" {
		t.Fatalf("first page links %v", body.Links)
	}
	if _, present := body.Links["prev"]; present {
		t.Fatalf("first page has prev %v", body.Links)
	}
	// SR-393 c:42d792ad other parameters kept, page and per_page set to their effective values, keys in order.
	_, body = writePage(t, base+"/api/v1/projects/p/filters/9/issues?zeta=last&page=2&alpha=first&per_page=10", []string{"c"}, api.Page{Number: 2, PerPage: 10}, true)
	if body.Links["self"] != "/api/v1/projects/p/filters/9/issues?alpha=first&page=2&per_page=10&zeta=last" ||
		body.Links["next"] != "/api/v1/projects/p/filters/9/issues?alpha=first&page=3&per_page=10&zeta=last" ||
		body.Links["prev"] != "/api/v1/projects/p/filters/9/issues?alpha=first&page=1&per_page=10&zeta=last" {
		t.Fatalf("middle page links %v", body.Links)
	}
	// SR-393 c:42d792ad last page: no next, prev present.
	_, body = writePage(t, base+"/api/v1/things?per_page=2&page=2", []string{"e"}, api.Page{Number: 2, PerPage: 2}, false)
	if _, present := body.Links["next"]; present || body.Links["prev"] != "/api/v1/things?page=1&per_page=2" || body.Links["self"] != "/api/v1/things?page=2&per_page=2" {
		t.Fatalf("last page links %v", body.Links)
	}
	// SR-393 c:42d792ad a page past the end is 200 with empty items, no next and a prev to page-1.
	w, body = writePage(t, base+"/api/v1/things?page=9", nil, api.Page{Number: 9, PerPage: 50}, false)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"items":[]`) || len(body.Items) != 0 {
		t.Fatalf("past-the-end page %d %q", w.Code, w.Body.String())
	}
	if _, present := body.Links["next"]; present || body.Links["prev"] != "/api/v1/things?page=8&per_page=50" || body.Links["self"] != "/api/v1/things?page=9&per_page=50" {
		t.Fatalf("past-the-end links %v", body.Links)
	}
	// SR-393 c:42d792ad items is [] when empty, also on the first page.
	w, body = writePage(t, base+"/api/v1/things", []string{}, api.Page{Number: 1, PerPage: 50}, false)
	if !strings.Contains(w.Body.String(), `"items":[]`) || len(body.Links) != 1 {
		t.Fatalf("empty first page %q", w.Body.String())
	}
}
