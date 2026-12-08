package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/id"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const (
	searchFilterPath  = "/workspace/search"
	filterActionsPath = "/workspace/filter-actions"
	printPath         = "/workspace/print"
	summaryPath       = "/workspace/summary"
	summaryReportPath = "/workspace/reports/summary"
)

type CompatibilityFilterStore interface {
	Permissions(context.Context, string, string) (reporting.FilterPermissions, error)
	Working(context.Context, string, string, reporting.CompatibilityFilter) (reporting.CompatibilityFilter, error)
	UpdateWorking(context.Context, string, string, reporting.CompatibilityFilter, func(reporting.CompatibilityFilter) (reporting.CompatibilityFilter, error)) (reporting.CompatibilityFilter, error)
	RestoreWorking(context.Context, string, string, string) (reporting.CompatibilityFilter, error)
	Named(context.Context, string, string, string) (reporting.CompatibilityFilter, error)
}

type CompatibilityReader interface {
	reporting.Reader
	ReadSummary(context.Context, reporting.Request) ([]reporting.SummaryCount, error)
}

type compatibilityEndpoints struct {
	server *Server
	config reporting.FilterConfig
	store  CompatibilityFilterStore
	reader CompatibilityReader
	state  *reporting.FilterState
	secret [32]byte
}

func (s *Server) AttachCompatibilityFilters(config reporting.FilterConfig, store CompatibilityFilterStore, reader CompatibilityReader) error {
	if err := config.Validate(); err != nil {
		return err
	}
	if ns, ok := store.(NamedViewStore); ok && s.namedViews == nil {
		if err := s.AttachNamedViews(ns); err != nil {
			return err
		}
	}
	if exp, ok := reader.(CSVExporter); ok && s.csvExporter == nil {
		s.AttachCSVExporter(exp)
	}
	endpoints := &compatibilityEndpoints{server: s, config: config, store: store, reader: reader}
	if _, err := rand.Read(endpoints.secret[:]); err != nil {
		return err
	}
	endpoints.state = reporting.NewFilterState(config.Clock, func(token, actor string) bool {
		verified, live := s.sessions.Actor(token)
		return live && verified == actor
	})
	s.sessions.OnSessionEnd(func(binding identity.SessionBinding) {
		endpoints.state.RevokeDigest(binding.Digest())
	})
	s.compatibilityFilters = endpoints
	s.AttachQueueFilters(endpoints, endpoints.route)
	return nil
}

func compatibilityValue(values []string, required bool) (string, error) {
	if len(values) == 0 && !required {
		return "", nil
	}
	if len(values) != 1 {
		return "", reporting.ErrInvalidFilter
	}
	value, err := url.QueryUnescape(values[0])
	if err != nil || !utf8.ValidString(value) || strings.ContainsRune(value, 0) || required && value == "" {
		return "", reporting.ErrInvalidFilter
	}
	return value, nil
}

func parseCompatibilityView(raw map[string][]string, req *reporting.Request) error {
	if req.RawQueryBytes > maxFormBytes {
		return reporting.ErrInvalidFilter
	}
	mode, err := compatibilityValue(raw["view"], true)
	if err != nil {
		return err
	}
	req.View = mode
	switch mode {
	case "working":
		if len(raw["filter"]) != 0 {
			return reporting.ErrInvalidFilter
		}
	case "temporary":
		key, err := compatibilityValue(raw["filter"], true)
		if err != nil || !signatureValue(key) {
			return reporting.ErrInvalidFilter
		}
		req.Filter = key
	default:
		return reporting.ErrInvalidFilter
	}
	return nil
}

func (h *compatibilityEndpoints) Parse(_ context.Context, raw map[string][]string, req *reporting.Request) error {
	if len(raw["view"]) == 0 && len(raw["filter"]) == 0 {
		filter, err := reporting.ParseOrdinaryFilter(raw)
		req.Search, req.Status, req.Category, req.Severity = filter.Query, filter.Status, filter.Category, filter.Severity
		return err
	}
	if len(raw["q"]) != 0 || len(raw["status"]) != 0 {
		return reporting.ErrInvalidFilter
	}
	if err := parseCompatibilityView(raw, req); err != nil {
		return err
	}
	if req.View == "temporary" {
		return h.resolve(req)
	}
	return nil
}

func (h *compatibilityEndpoints) resolve(req *reporting.Request) error {
	snapshot, err := h.state.Resolve(req.Session, req.Actor, req.Project, req.Filter)
	if err != nil {
		return err
	}
	req.Compatibility = &snapshot.Filter
	return nil
}

func (h *compatibilityEndpoints) route(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.EscapedPath()
	switch path {
	case filterActionsPath:
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
		} else {
			h.actions(w, r)
		}
	case searchFilterPath, printPath, summaryPath, summaryReportPath:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
		} else {
			h.read(w, r, path)
		}
	default:
		return false
	}
	return true
}

func (h *compatibilityEndpoints) session(w http.ResponseWriter, r *http.Request) (reporting.Request, bool) {
	token := requestSession(r)
	actor, ok := h.server.sessions.Actor(token)
	if _, found := h.server.sessions.Profile(actor); !ok || !found {
		http.Redirect(w, r, signInPath, http.StatusSeeOther)
		return reporting.Request{}, false
	}
	return reporting.Request{Actor: actor, Session: token, RawQueryBytes: len(r.URL.RawQuery)}, true
}

func (h *compatibilityEndpoints) scope(w http.ResponseWriter, r *http.Request, raw map[string][]string, req *reporting.Request) bool {
	selected := raw["project"]
	delete(raw, "project")
	if len(selected) == 0 {
		return true
	}
	scope, err := compatibilityValue(selected, true)
	if err != nil || !id.IsCanonical(scope) || h.server.projects == nil {
		projectUnavailable(w)
		return false
	}
	if _, err := h.server.projects.Lookup(r.Context(), req.Actor, scope); err != nil {
		queueFailure(w, err)
		return false
	}
	req.Project = scope
	return true
}

func (h *compatibilityEndpoints) read(w http.ResponseWriter, r *http.Request, path string) {
	req, authenticated := h.session(w, r)
	if !authenticated {
		return
	}
	raw, valid := workspaceQuery(r.URL.RawQuery)
	if !valid {
		http.Error(w, "Invalid workspace query.", http.StatusBadRequest)
		return
	}
	if !h.scope(w, r, raw, &req) {
		return
	}
	switch path {
	case searchFilterPath:
		h.search(w, r, req, raw)
	case printPath:
		if req.RawQueryBytes > maxFormBytes {
			queueFailure(w, reporting.ErrInvalidFilter)
			return
		}
		if err := h.Parse(r.Context(), raw, &req); err != nil {
			queueFailure(w, err)
			return
		}
		var valid bool
		req.Page, req.ExplicitPage, valid = workspacePage(raw["page"])
		if !valid {
			http.Error(w, "Invalid queue page.", http.StatusBadRequest)
			return
		}
		h.print(w, r, req)
	case summaryPath:
		h.summary(w, r, req, raw)
	case summaryReportPath:
		h.summaryReport(w, r, req, raw)
	}
}

func (h *compatibilityEndpoints) recheckScope(ctx context.Context, req reporting.Request) error {
	if req.Project == "" {
		return nil
	}
	_, err := h.server.projects.Lookup(ctx, req.Actor, req.Project)
	return err
}

func allowFilterNavigation(r *http.Request) bool {
	site := r.Header.Values("Sec-Fetch-Site")
	mode := r.Header.Values("Sec-Fetch-Mode")
	destination := r.Header.Values("Sec-Fetch-Dest")
	return len(site) == 1 && (site[0] == "same-origin" || site[0] == "none") &&
		len(mode) == 1 && mode[0] == "navigate" &&
		len(destination) == 1 && destination[0] == "document"
}

// UR-94-0 and SR-128-0: a temporary search consumes a session slot only for
// authorized, same-origin or direct top-level navigation.
func (h *compatibilityEndpoints) search(w http.ResponseWriter, r *http.Request, req reporting.Request, raw map[string][]string) {
	if !allowFilterNavigation(r) {
		http.Error(w, "Request origin not allowed.", http.StatusForbidden)
		return
	}
	if req.RawQueryBytes > maxFormBytes {
		queueFailure(w, reporting.ErrInvalidFilter)
		return
	}
	destination := workspacePath
	if rawPrint, present := raw["print"]; present {
		print, err := optionalFilterBool(rawPrint)
		delete(raw, "print")
		if err != nil {
			queueFailure(w, err)
			return
		}
		if *print {
			destination = printPath
		}
	}
	filter, err := h.config.Overlay(h.config.Defaults(true), raw, true)
	if err != nil {
		queueFailure(w, err)
		return
	}
	key, err := h.state.Apply(req.Session, req.Actor, req.Project, reporting.FilterStateAction{},
		func(*reporting.FilterSnapshot) (reporting.CompatibilityFilter, error) {
			return filter, h.recheckScope(r.Context(), req)
		})
	if err != nil {
		filterFailure(w, err)
		return
	}
	req.View, req.Filter = "temporary", key
	http.Redirect(w, r, filterURL(destination, req), http.StatusSeeOther)
}

func optionalFilterBool(values []string) (*bool, error) {
	if len(values) == 0 {
		return nil, nil
	}
	raw, err := compatibilityValue(values, true)
	if err != nil {
		return nil, err
	}
	value := false
	switch raw {
	case "1", "true":
		value = true
	case "0", "false":
	default:
		return nil, reporting.ErrInvalidFilter
	}
	return &value, nil
}

func (h *compatibilityEndpoints) sign(req reporting.Request, action string) string {
	scope, _ := json.Marshal([6]string{filterActionsPath, action, req.Session, req.Actor, req.Project, req.Filter})
	mac := hmac.New(sha256.New, h.secret[:])
	_, _ = mac.Write(scope)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (h *compatibilityEndpoints) actionInput(w http.ResponseWriter, r *http.Request) (map[string][]string, bool) {
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != h.server.origin {
		http.Error(w, "Request origin not allowed.", http.StatusForbidden)
		return nil, false
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/x-www-form-urlencoded" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) || r.URL.RawQuery != "" {
		queueFailure(w, reporting.ErrInvalidFilter)
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxFormBytes+1))
	if err != nil || len(body) > maxFormBytes {
		queueFailure(w, reporting.ErrInvalidFilter)
		return nil, false
	}
	fields, valid := workspaceQuery(string(body))
	if !valid {
		queueFailure(w, reporting.ErrInvalidFilter)
		return nil, false
	}
	return fields, true
}

type filterAction struct {
	kind, destination, named string
	override                 *bool
	force                    bool
}

func parseFilterAction(raw map[string][]string) (filterAction, error) {
	var action filterAction
	var err error
	action.kind, err = compatibilityValue(raw["action"], true)
	if err != nil {
		return action, err
	}
	switch action.kind {
	case "reset", "fresh", "merge", "restore", "generalize":
	default:
		return action, reporting.ErrInvalidFilter
	}
	if action.destination, err = compatibilityValue(raw["destination"], false); err != nil {
		return action, err
	}
	switch action.destination {
	case "", "browse":
		action.destination = workspacePath
	case "print":
		action.destination = printPath
	case "summary":
		action.destination = summaryPath
	default:
		return action, reporting.ErrInvalidFilter
	}
	if action.override, err = optionalFilterBool(raw["temporary"]); err != nil {
		return action, err
	}
	force, err := optionalFilterBool(raw["new"])
	if err != nil {
		return action, err
	}
	action.force = force != nil && *force
	action.named, err = compatibilityValue(raw["named_filter"], action.kind == "restore")
	if err != nil || (action.kind == "restore" && !id.IsCanonical(action.named)) ||
		(action.kind != "restore" && len(raw["named_filter"]) != 0) {
		return action, reporting.ErrInvalidFilter
	}
	for _, reserved := range []string{"action", "view", "filter", "form_token", "destination", "temporary", "new", "named_filter"} {
		delete(raw, reserved)
	}
	if action.kind != "fresh" && action.kind != "merge" && len(raw) != 0 {
		return action, reporting.ErrInvalidFilter
	}
	return action, nil
}

// UR-95-0 and SR-129-0: only this session- and action-bound POST may alter
// a verified actor's working row or update its authorized temporary key.
func (h *compatibilityEndpoints) actions(w http.ResponseWriter, r *http.Request) {
	req, authenticated := h.session(w, r)
	if !authenticated {
		return
	}
	raw, accepted := h.actionInput(w, r)
	if !accepted || !h.scope(w, r, raw, &req) {
		return
	}
	if err := parseCompatibilityView(raw, &req); err != nil {
		queueFailure(w, err)
		return
	}
	token, tokenErr := compatibilityValue(raw["form_token"], true)
	kind, kindErr := compatibilityValue(raw["action"], true)
	if tokenErr != nil || kindErr != nil || !hmac.Equal([]byte(token), []byte(h.sign(req, kind))) {
		http.Error(w, "Filter form not allowed.", http.StatusForbidden)
		return
	}
	if !h.server.allowMutation(w, req.Actor) {
		return
	}
	action, err := parseFilterAction(raw)
	if err != nil {
		queueFailure(w, err)
		return
	}
	var source *reporting.FilterSnapshot
	if req.Filter != "" {
		value, err := h.state.Resolve(req.Session, req.Actor, req.Project, req.Filter)
		if err != nil {
			queueFailure(w, err)
			return
		}
		source = &value
	}
	permissions, err := h.store.Permissions(r.Context(), req.Actor, req.Project)
	if err != nil {
		queueFailure(w, err)
		return
	}
	if action.kind == "restore" && !permissions.Named {
		queueFailure(w, reporting.ErrFilterUnavailable)
		return
	}
	persist := source == nil || source.Persistent
	if action.override != nil {
		persist = !*action.override
	}
	persist = persist && permissions.Persistent
	options := reporting.FilterStateAction{
		SourceKey: req.Filter, ForceNew: action.force, Persistent: persist,
		Unkeyed: persist && action.destination == summaryPath,
	}
	key, err := h.state.Apply(req.Session, req.Actor, req.Project, options,
		func(locked *reporting.FilterSnapshot) (reporting.CompatibilityFilter, error) {
			return h.apply(r.Context(), req, action, raw, locked, permissions.Persistent, persist)
		})
	if err != nil {
		filterFailure(w, err)
		return
	}
	req.View, req.Filter = "", key
	if key != "" {
		req.View = "temporary"
	}
	http.Redirect(w, r, filterURL(action.destination, req), http.StatusSeeOther)
}

func (h *compatibilityEndpoints) apply(ctx context.Context, req reporting.Request, action filterAction, raw map[string][]string, source *reporting.FilterSnapshot, eligible, persist bool) (reporting.CompatibilityFilter, error) {
	if err := h.recheckScope(ctx, req); err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	if action.kind == "restore" {
		if persist {
			return h.store.RestoreWorking(ctx, req.Actor, req.Project, action.named)
		}
		return h.store.Named(ctx, req.Actor, req.Project, action.named)
	}
	defaults := h.config.Defaults(false)
	update := func(base reporting.CompatibilityFilter) (reporting.CompatibilityFilter, error) {
		if source != nil {
			base = source.Filter
		}
		switch action.kind {
		case "reset":
			return defaults, nil
		case "fresh":
			return h.config.Overlay(defaults, raw, false)
		case "merge":
			return h.config.Overlay(base, raw, false)
		case "generalize":
			return base.Generalize(), nil
		}
		return reporting.CompatibilityFilter{}, reporting.ErrInvalidFilter
	}
	if persist {
		return h.store.UpdateWorking(ctx, req.Actor, req.Project, defaults, update)
	}
	if source != nil || !eligible || action.kind == "fresh" || action.kind == "reset" {
		return update(defaults)
	}
	base, err := h.store.Working(ctx, req.Actor, req.Project, defaults)
	if err != nil {
		return reporting.CompatibilityFilter{}, err
	}
	return update(base)
}

func filterFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, reporting.ErrFilterLimit):
		http.Error(w, "Temporary filter limit reached.", http.StatusConflict)
	case errors.Is(err, reporting.ErrSummaryUnavailable):
		http.Error(w, "Summary unavailable.", http.StatusForbidden)
	default:
		queueFailure(w, err)
	}
}

func filterURL(path string, req reporting.Request) string {
	return path + strings.TrimPrefix(queueURL(req, 0, ""), workspacePath)
}

var printFilterTemplate = template.Must(template.New("print").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Print issues</title></head>
<body><main><h1>Print issues</h1><a href="{{.Browse}}">Back to workspace</a><table><thead><tr><th>ID</th><th>Summary</th><th>Project</th><th>Status</th></tr></thead>
<tbody>{{range .Queue.Rows}}<tr data-issue-id="{{.ID}}"><td>{{.ID}}</td><td>{{.Summary}}</td><td>{{.Project}}</td><td>{{.Status}}</td></tr>{{end}}</tbody></table>
<nav>{{if .Previous}}<a rel="prev" href="{{.Previous}}">Previous</a>{{end}} {{if .Next}}<a rel="next" href="{{.Next}}">Next</a>{{end}}</nav>
</main>` + protectedHistory + `</body></html>`))

func (h *compatibilityEndpoints) print(w http.ResponseWriter, r *http.Request, req reporting.Request) {
	queue, err := h.reader.ReadQueue(r.Context(), req)
	if err != nil {
		filterFailure(w, err)
		return
	}
	path := func(page int64) string {
		if page == 0 {
			return ""
		}
		return printPath + strings.TrimPrefix(queueURL(req, page, ""), workspacePath)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = printFilterTemplate.Execute(w, struct {
		Queue                  reporting.Queue
		Browse, Previous, Next string
	}{queue, queueURL(req, queue.Page, ""), path(queue.Previous), path(queue.Next)})
}

// SummaryReportReader provides multi-dimension summary breakdowns with project IDs for drill-through.
// SR-360-0
type SummaryReportReader interface {
	ReadSummaryReport(context.Context, reporting.Request) ([]reporting.SummaryBreakdown, error)
}

var summaryFilterTemplate = template.Must(template.New("summary").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Issue summary</title></head>
<body><main><h1>Issue summary</h1><h2>By status</h2><dl>{{range .}}{{if .Status}}<dt>{{.Status}}</dt><dd data-summary-status="{{.Status}}" data-open="{{.Open}}" data-resolved="{{.Resolved}}" data-closed="{{.Closed}}">{{.Total}}</dd>{{end}}{{end}}</dl>
<h2>By project</h2><dl>{{range .}}{{if .Project}}<dt>{{.Project}}</dt><dd data-summary-project="{{.Project}}" data-open="{{.Open}}" data-resolved="{{.Resolved}}" data-closed="{{.Closed}}">{{.Total}}</dd>{{end}}{{end}}</dl></main>` + protectedHistory + `</body></html>`))

var summaryReportTemplate = template.Must(template.New("summary-report").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Issue summary</title></head>
<body><main><h1>Issue summary</h1>
<h2>By status</h2><dl>{{range .Breakdowns}}{{if eq .Dimension "status"}}<dt><a href="/workspace?{{if $.Project}}project={{$.Project}}&{{end}}status={{.Key}}">{{.Label}}</a></dt><dd data-summary-status="{{.Label}}" data-open="{{.Open}}" data-resolved="{{.Resolved}}" data-closed="{{.Closed}}">{{.Total}}</dd>{{end}}{{end}}</dl>
<h2>By project</h2><dl>{{range .Breakdowns}}{{if eq .Dimension "project"}}<dt><a href="/workspace?project={{.Key}}">{{.Label}}</a></dt><dd data-summary-project="{{.Label}}" data-project-id="{{.Key}}" data-open="{{.Open}}" data-resolved="{{.Resolved}}" data-closed="{{.Closed}}">{{.Total}}</dd>{{end}}{{end}}</dl>
<h2>By category</h2><dl>{{range .Breakdowns}}{{if eq .Dimension "category"}}<dt><a href="/workspace?{{if $.Project}}project={{$.Project}}&{{end}}category={{.Key}}">{{.Label}}</a></dt><dd data-summary-category="{{.Label}}" data-open="{{.Open}}" data-resolved="{{.Resolved}}" data-closed="{{.Closed}}">{{.Total}}</dd>{{end}}{{end}}</dl>
<h2>By severity</h2><dl>{{range .Breakdowns}}{{if eq .Dimension "severity"}}<dt><a href="/workspace?{{if $.Project}}project={{$.Project}}&{{end}}severity={{.Key}}">{{.Label}}</a></dt><dd data-summary-severity="{{.Label}}" data-open="{{.Open}}" data-resolved="{{.Resolved}}" data-closed="{{.Closed}}">{{.Total}}</dd>{{end}}{{end}}</dl>
</main>` + protectedHistory + `</body></html>`))

func (h *compatibilityEndpoints) summary(w http.ResponseWriter, r *http.Request, req reporting.Request, raw map[string][]string) {
	permissions, err := h.store.Permissions(r.Context(), req.Actor, req.Project)
	if err != nil {
		queueFailure(w, err)
		return
	}
	if !permissions.Summary {
		filterFailure(w, reporting.ErrSummaryUnavailable)
		return
	}
	if req.RawQueryBytes > maxFormBytes {
		queueFailure(w, reporting.ErrInvalidFilter)
		return
	}
	if len(raw["view"]) == 0 && len(raw["filter"]) == 0 && len(raw["q"]) == 0 && len(raw["status"]) == 0 {
		if sr, ok := h.reader.(SummaryReportReader); ok {
			breakdowns, err := sr.ReadSummaryReport(r.Context(), req)
			if err != nil {
				filterFailure(w, err)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = summaryReportTemplate.Execute(w, struct {
				Project    string
				Breakdowns []reporting.SummaryBreakdown
			}{Project: req.Project, Breakdowns: breakdowns})
			return
		}
		req.View = "summary-defaults"
	} else {
		if err := parseCompatibilityView(raw, &req); err != nil || req.View != "temporary" ||
			len(raw["q"]) != 0 || len(raw["status"]) != 0 {
			queueFailure(w, reporting.ErrInvalidFilter)
			return
		}
		if err := h.resolve(&req); err != nil {
			queueFailure(w, err)
			return
		}
	}
	rows, err := h.reader.ReadSummary(r.Context(), req)
	if err != nil {
		filterFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = summaryFilterTemplate.Execute(w, rows)
}

func (h *compatibilityEndpoints) summaryReport(w http.ResponseWriter, r *http.Request, req reporting.Request, raw map[string][]string) {
	permissions, err := h.store.Permissions(r.Context(), req.Actor, req.Project)
	if err != nil {
		queueFailure(w, err)
		return
	}
	if !permissions.Summary {
		filterFailure(w, reporting.ErrSummaryUnavailable)
		return
	}
	if req.RawQueryBytes > maxFormBytes {
		queueFailure(w, reporting.ErrInvalidFilter)
		return
	}
	if len(raw["view"]) == 0 && len(raw["filter"]) == 0 && len(raw["q"]) == 0 && len(raw["status"]) == 0 {
		if sr, ok := h.reader.(SummaryReportReader); ok {
			breakdowns, err := sr.ReadSummaryReport(r.Context(), req)
			if err != nil {
				filterFailure(w, err)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = summaryReportTemplate.Execute(w, struct {
				Project    string
				Breakdowns []reporting.SummaryBreakdown
			}{Project: req.Project, Breakdowns: breakdowns})
			return
		}
		req.View = "summary-defaults"
	} else {
		if err := parseCompatibilityView(raw, &req); err != nil || req.View != "temporary" ||
			len(raw["q"]) != 0 || len(raw["status"]) != 0 {
			queueFailure(w, reporting.ErrInvalidFilter)
			return
		}
		if err := h.resolve(&req); err != nil {
			queueFailure(w, err)
			return
		}
	}
	rr, ok := h.reader.(SummaryReportReader)
	if !ok {
		http.Error(w, "Summary report is unavailable.", http.StatusServiceUnavailable)
		return
	}
	breakdowns, err := rr.ReadSummaryReport(r.Context(), req)
	if err != nil {
		filterFailure(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = summaryReportTemplate.Execute(w, struct {
		Project    string
		Breakdowns []reporting.SummaryBreakdown
	}{Project: req.Project, Breakdowns: breakdowns})
}

type filterForm struct {
	Action, Label, Token string
}

type filterPanel struct {
	View, Key, Search       string
	Working, Print, Summary string
	Forms                   []filterForm
}

func (h *compatibilityEndpoints) panel(req reporting.Request) *filterPanel {
	working := reporting.Request{Project: req.Project, View: "working"}
	panel := &filterPanel{View: req.View, Key: req.Filter, Working: queueURL(working, 0, "")}
	if req.View == "" {
		return panel
	}
	if req.Compatibility != nil {
		panel.Search = req.Compatibility.Search
	}
	panel.Print = filterURL(printPath, req)
	summary := req
	if req.View == "working" {
		summary.View = ""
	}
	panel.Summary = filterURL(summaryPath, summary)
	for _, action := range []struct{ name, label string }{
		{"fresh", "Apply new filter"}, {"merge", "Update filter"}, {"reset", "Reset working filter"},
		{"generalize", "Generalize filter"}, {"restore", "Restore saved filter"},
	} {
		panel.Forms = append(panel.Forms, filterForm{Action: action.name, Label: action.label, Token: h.sign(req, action.name)})
	}
	return panel
}
