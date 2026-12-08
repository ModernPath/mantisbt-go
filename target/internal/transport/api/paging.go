package api

import (
	"errors"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
)

// Page identifies the requested one-based page and its effective size.
type Page struct {
	Number  int
	PerPage int
}

// PageError identifies the request field that contains an invalid page value.
type PageError struct {
	Field string
}

func (e PageError) Error() string { return "Invalid " + e.Field + "." }

// ParsePage parses the shared native collection pagination parameters.
// SR-393 c:8218a5ee
func ParsePage(r *http.Request) (Page, error) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return Page{}, PageError{Field: "query"}
	}
	number, err := pageParameter(query, "page", 1, math.MaxInt)
	if err != nil {
		return Page{}, err
	}
	perPage, err := pageParameter(query, "per_page", 50, 250)
	if err != nil {
		return Page{}, err
	}
	// SR-393 c:8218a5ee any integer page >= 1 is valid; a page past the end is
	// an empty page (c:42d792ad), so the offset saturates rather than refusing.
	return Page{Number: number, PerPage: perPage}, nil
}

// RefusePage writes the 400 validation_failed refusal naming the invalid page
// field in fields (SR-393 c:8218a5ee).
func RefusePage(w http.ResponseWriter, r *http.Request, err error) {
	var invalid PageError
	if errors.As(err, &invalid) {
		WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid page request.", []string{invalid.Field})
		return
	}
	WriteError(w, r, http.StatusBadRequest, "validation_failed", "Invalid page request.", nil)
}

func pageParameter(query url.Values, field string, fallback, limit int) (int, error) {
	values, present := query[field]
	if !present {
		return fallback, nil
	}
	if len(values) != 1 {
		return 0, PageError{Field: field}
	}
	number, err := strconv.Atoi(values[0])
	if err != nil || number < 1 || number > limit {
		return 0, PageError{Field: field}
	}
	return number, nil
}

type pageLinks struct {
	Self string `json:"self"`
	Next string `json:"next,omitempty"`
	Prev string `json:"prev,omitempty"`
}

type pageResponse struct {
	Items   any       `json:"items"`
	Number  int       `json:"page"`
	PerPage int       `json:"per_page"`
	Links   pageLinks `json:"links"`
}

// WritePage writes an ordered page returned by a collection reader. The caller
// removes its extra fetched row and passes whether that row exists as hasNext.
// SR-393 c:42d792ad
func WritePage(w http.ResponseWriter, r *http.Request, items any, page Page, hasNext bool) {
	collection := reflect.ValueOf(items)
	if !collection.IsValid() || (collection.Kind() == reflect.Slice && collection.IsNil()) {
		items = []any{}
	}
	query := r.URL.Query()
	query.Set("per_page", strconv.Itoa(page.PerPage))
	link := func(number int) string {
		query.Set("page", strconv.Itoa(number))
		return r.URL.Path + "?" + query.Encode()
	}
	links := pageLinks{Self: link(page.Number)}
	if hasNext && page.Number < math.MaxInt {
		links.Next = link(page.Number + 1)
	}
	if page.Number > 1 {
		links.Prev = link(page.Number - 1)
	}
	writeJSON(w, http.StatusOK, pageResponse{Items: items, Number: page.Number, PerPage: page.PerPage, Links: links})
}
