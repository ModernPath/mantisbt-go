package web

import (
	"context"
	"html/template"
	"net/http"
	"time"

	"mantisbtmodern.local/pilot/internal/operations"
)

// Diagnostics paths.
const (
	readinessPath          = "/readyz"
	installationPath       = "/workspace/admin"
	checkInstallationPath  = "/workspace/admin/check"
	databaseStatisticsPath = "/workspace/admin/statistics"
)

// checkWriteDeadline covers the 300-second run limit of SR-355-0 plus a margin.
const checkWriteDeadline = 300*time.Second + 15*time.Second

// AdministratorAuthority answers whether a verified actor is an Administrator.
type AdministratorAuthority interface {
	Administrator(ctx context.Context, actorID string) (bool, error)
}

// DiagnosticsReader runs the diagnostics reads of the three pages.
type DiagnosticsReader interface {
	RunChecks(context.Context) operations.CheckReport
	Installation(context.Context) operations.Installation
	CountStores(context.Context) operations.CountReport
}

// Readiness answers the readiness probe.
type Readiness interface {
	Ready() bool
}

type diagnostics struct {
	administrators AdministratorAuthority
	reader         DiagnosticsReader
}

// AttachDiagnostics enables the Administrator diagnostics pages.
func (s *Server) AttachDiagnostics(administrators AdministratorAuthority, reader DiagnosticsReader) {
	s.diagnostics = &diagnostics{administrators: administrators, reader: reader}
}

// AttachReadiness sets the readiness check of GET /readyz; without one, as
// without a database, the deployment is ready.
func (s *Server) AttachReadiness(readiness Readiness) {
	s.readiness = readiness
}

// SR-355-0 c:49b23ba7 no session; the body names no check, count, version or error.
func (s *Server) readinessProbe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	s.answerReadiness(w)
}

func (s *Server) answerReadiness(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if s.readiness == nil || s.readiness.Ready() {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready"))
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte("not ready"))
}

// SR-358-0 c:1117ed2f signed out: sign-in; not an Administrator: 403 before any
// diagnostic read; undetermined: the /readyz answer; no database: 404.
func (s *Server) administratorOnly(w http.ResponseWriter, r *http.Request, page func(http.ResponseWriter, *http.Request)) {
	if s.diagnostics == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		methodNotAllowed(w, "GET")
		return
	}
	actorID, authenticated := s.sessions.Actor(requestSession(r))
	if _, found := s.sessions.Profile(actorID); !authenticated || !found {
		http.Redirect(w, r, signInPath, http.StatusSeeOther)
		return
	}
	administrator, err := s.diagnostics.administrators.Administrator(r.Context(), actorID)
	if err != nil {
		s.answerReadiness(w)
		return
	}
	if !administrator {
		http.Error(w, "Access denied.", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	page(w, r)
}

const diagnosticsHead = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>{{.Title}} · MantisBT</title></head>
<body><main><h1>{{.Title}}</h1>`

const diagnosticsNav = `<nav aria-label="Diagnostics"><a href="/workspace/admin">Installation Information</a> · <a href="/workspace/admin/check">Check Installation</a> · <a href="/workspace/admin/statistics">Database Statistics</a></nav>`

var checkInstallationTemplate = template.Must(template.New("check").Parse(diagnosticsHead + diagnosticsNav + `
<p>Verbosity: <a href="/workspace/admin/check?show_all={{if .ShowPassed}}0{{else}}1{{end}}&amp;show_errors={{if .ShowErrors}}1{{else}}0{{end}}">{{if .ShowPassed}}Hide{{else}}Show{{end}} passed tests</a> | <a href="/workspace/admin/check?show_all={{if .ShowPassed}}1{{else}}0{{end}}&amp;show_errors={{if .ShowErrors}}0{{else}}1{{end}}">{{if .ShowErrors}}Hide{{else}}Show{{end}} verbose error messages</a></p>
<table>{{range .Families}}
<tbody data-family="{{.Name}}"><tr><th colspan="3">{{.Name}}</th></tr>{{range .Rows}}
<tr class="check" data-family="{{.Family}}" data-status="{{.Status}}"><td>{{.Name}}</td><td>{{if eq .Status "INFO"}}{{.Value}}{{else}}{{.Status}}{{end}}</td><td>{{.Category}}</td></tr>{{if and $.ShowErrors .Detail}}
<tr class="detail"><td colspan="3">{{.Detail}}</td></tr>{{end}}{{end}}
</tbody>{{end}}
</table>
<p id="check-notice-{{.Verdict}}" role="status">{{.Sentence}}</p>
</main></body></html>`))

type checkFamily struct {
	Name string
	Rows []operations.CheckResult
}

// UR-294-0 c:cec5aab5 failed checks and warnings by family and name, the verdict
// sentence, and the two independent verbosity controls (legacy show_all, show_errors).
func (s *Server) checkInstallation(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	showPassed, showErrors := query.Get("show_all") == "1", query.Get("show_errors") == "1"
	// The run may take its 300-second limit, beyond the server's write timeout.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(checkWriteDeadline))
	report := s.diagnostics.reader.RunChecks(r.Context())
	families := make([]checkFamily, len(operations.Families))
	index := map[string]int{}
	for i, name := range operations.Families {
		families[i].Name = name
		index[name] = i
	}
	for _, row := range report.Visible(showPassed) {
		i, known := index[row.Family]
		if !known {
			i = len(families)
			index[row.Family] = i
			families = append(families, checkFamily{Name: row.Family})
		}
		families[i].Rows = append(families[i].Rows, row)
	}
	_ = checkInstallationTemplate.Execute(w, map[string]any{
		"Title": "Check Installation", "ShowPassed": showPassed, "ShowErrors": showErrors,
		"Families": families, "Verdict": string(report.Verdict), "Sentence": report.Verdict.Sentence(),
	})
}

var installationTemplate = template.Must(template.New("installation").Parse(diagnosticsHead + `
<table>
<tr><th>Build revision</th><td>{{.Revision}}</td></tr>
<tr><th>Build modified</th><td>{{.Modified}}</td></tr>
<tr><th>Go runtime version</th><td>{{.GoVersion}}</td></tr>
<tr><th>Database driver version</th><td>{{.DriverVersion}}</td></tr>
<tr><th>PostgreSQL server version</th><td>{{.ServerVersion}}</td></tr>
<tr><th>Migration version</th><td>{{.MigrationVersion}}</td></tr>
</table>
<nav aria-label="Diagnostics"><a href="/workspace/admin/check">Check Installation</a> · <a href="/workspace/admin/statistics">Database Statistics</a></nav>
</main></body></html>`))

// UR-295-0 c:90e4a9fc and SR-356-0 c:6bb8eeab exactly the six facts; no path, no schema, no connection setting.
func (s *Server) installationInformation(w http.ResponseWriter, r *http.Request) {
	facts := s.diagnostics.reader.Installation(r.Context())
	_ = installationTemplate.Execute(w, struct {
		Title string
		operations.Installation
	}{"Installation Information", facts})
}

var statisticsTemplate = template.Must(template.New("statistics").Parse(diagnosticsHead + diagnosticsNav + `
<table><thead><tr><th scope="col">Store</th><th scope="col">Record count</th></tr></thead><tbody>{{range .Stores}}
<tr data-store="{{.Store}}" data-status="{{.Status}}"><td>{{.Store}}</td><td>{{if eq .Status "counted"}}{{.Count}}{{else}}{{.Status}}{{end}}</td></tr>{{end}}
</tbody></table>
</main></body></html>`))

// UR-296-0 c:637d9cd4 each listed store with its count, or failed or timed out by name.
func (s *Server) databaseStatistics(w http.ResponseWriter, r *http.Request) {
	report := s.diagnostics.reader.CountStores(r.Context())
	_ = statisticsTemplate.Execute(w, struct {
		Title  string
		Stores []operations.StoreCount
	}{"Database Statistics", report.Stores})
}
