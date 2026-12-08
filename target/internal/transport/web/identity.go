package web

import (
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"mantisbtmodern.local/pilot/internal/app"
	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/projects"
	"mantisbtmodern.local/pilot/internal/reporting"
)

const (
	sessionCookie = "__Host-mantis_session"
	signInPath    = "/workspace/sign-in"
	signOutPath   = "/workspace/sign-out"
	workspacePath = "/workspace"
	maxFormBytes  = 16384
)

var signInTemplate = template.Must(template.New("sign-in").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Sign in · MantisBT</title></head>
<body><main><h1>Sign in</h1>{{if .}}<p role="alert">Sign-in failed.</p>{{end}}
<form method="post" action="/workspace/sign-in">
<label for="username">Username</label><input id="username" name="username" autocomplete="username" required>
<label for="password">Password</label><input id="password" name="password" type="password" autocomplete="current-password" required>
<button type="submit">Sign in</button>
</form></main></body></html>`))

type Server struct {
	sessions             *identity.Service
	authority            string
	origin               string
	reports              *reportHandler
	projects             projects.Reader
	reportOptions        projects.ReportingReader
	queue                reporting.Reader
	queueFilters         WorkspaceFilterParser
	queueFilterRoutes    func(http.ResponseWriter, *http.Request) bool
	compatibilityFilters *compatibilityEndpoints
	navigation           issueNavigation
	issueDetails         IssueDetailsReader
	issueLifecycle       *issueLifecycleHandler
	issueDuplicate       *issueDuplicateHandler
	issueMove            *issueMoveHandler
	issueRelationships   *issueRelationshipHandler
	issueEdit            *issueEditHandler
	tokens               TokenSettings
	tags                 TagStore
	monitors             MonitorStore
	revisions            RevisionStore
	mailQueue            MailQueueStore
	reminders            ReminderStore
	projectAdmin         projects.GovernanceReader
	projectMembership    projects.MembershipService
	projectMetadata      projects.MetadataService
	siteRoleReader       identity.SiteRoleReader
	workflowAdmin        issues.WorkflowService
	scopedSettings       app.ScopedSettingsService
	adminConfirm         adminConfirmTokens
	namedViews           *namedViewEndpoints
	csvExporter          CSVExporter
	recovery             *identity.RecoveryService
	preferences          *identity.PreferenceService
	attachmentReader     issues.AttachmentReader
	attachmentUpload     *attachmentUploadHandler
	attachmentRemoval    *attachmentRemovalHandler
	noteCreate           *noteCreateHandler
	noteEdit             *noteEditHandler
	noteVisibility       *noteVisibilityHandler
	noteDelete           *noteDeleteHandler
	diagnostics          *diagnostics
	readiness            Readiness
	legacyLinks          LegacyLinkResolver
	writeFence           bool
	cohortGate           func(actorID string) bool
}

func New(sessions *identity.Service, authority, origin string) *Server {
	s := &Server{sessions: sessions, authority: authority, origin: origin}
	sessions.OnSessionEnd(s.navigation.remove)
	sessions.OnSessionEnd(s.adminConfirm.removeSession)
	return s
}

// ServeHTTP checks the actual TLS listener and canonical authority before routing.
func (s *Server) AttachMutationGates(writeFence bool, cohortGate func(actorID string) bool) {
	s.writeFence = writeFence
	s.cohortGate = cohortGate
}

func (s *Server) allowMutation(w http.ResponseWriter, actorID string) bool {
	if s.writeFence {
		http.Error(w, "Service is in cutover write-fence mode.", http.StatusServiceUnavailable)
		return false
	}
	if s.cohortGate != nil && !s.cohortGate(actorID) {
		http.Error(w, "Pilot cutover read-only for non-cohort actor.", http.StatusForbidden)
		return false
	}
	return true
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || r.Host != s.authority {
		http.Error(w, "Invalid request authority.", http.StatusBadRequest)
		return
	}
	if rawID, found := noteCreateSegment(r.RequestURI); found {
		s.createIssueNote(w, r, rawID)
		return
	}
	if issue, note, found := noteEditSegments(r.RequestURI); found {
		s.editIssueNote(w, r, issue, note)
		return
	}
	if issue, note, found := noteVisibilitySegments(r.RequestURI); found {
		s.changeIssueNoteVisibility(w, r, issue, note)
		return
	}
	if issue, note, found := noteDeleteSegments(r.RequestURI); found {
		s.deleteIssueNote(w, r, issue, note)
		return
	}
	if issue, found := attachmentUploadSegment(r.RequestURI); found {
		s.uploadIssueAttachments(w, r, issue)
		return
	}
	if issue, attachment, found := attachmentContentSegments(r.RequestURI); found {
		s.attachmentContent(w, r, issue, attachment)
		return
	}
	if issue, file, action, found := attachmentRemovalSegments(r.RequestURI); found {
		s.removeIssueAttachment(w, r, issue, file, action)
		return
	}
	if rawID, found := issueHandlerSegment(r.RequestURI); found {
		s.issueHandlers(w, r, rawID)
		return
	}
	if issue, found := issueLifecycleSegment(r.RequestURI); found {
		s.changeIssueLifecycle(w, r, issue)
		return
	}
	if issue, found := issueDuplicateSegment(r.RequestURI); found {
		s.resolveIssueDuplicate(w, r, issue)
		return
	}
	if issue, found := issueMoveSegment(r.RequestURI); found {
		s.moveIssue(w, r, issue)
		return
	}
	if issue, edge, confirmation, found := issueRelationshipSegments(r.RequestURI); found {
		s.issueRelationship(w, r, issue, edge, confirmation)
		return
	}
	if rawID, found := issueDetailSegment(r.RequestURI); found {
		s.issueDetail(w, r, rawID)
		return
	}
	if s.handleTagsRoute(w, r) || s.handleMonitorRoute(w, r) || s.handleRevisionRoute(w, r) || s.handleMailQueueRoute(w, r) || s.handleReminderRoute(w, r) {
		return
	}
	path := r.URL.EscapedPath()
	switch path {
	case "/":
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		destination := signInPath
		if _, signedIn := s.sessions.Actor(requestSession(r)); signedIn {
			destination = workspacePath
		}
		http.Redirect(w, r, destination, http.StatusSeeOther)
	case signInPath:
		switch r.Method {
		case http.MethodGet:
			renderSignIn(w, false)
		case http.MethodPost:
			s.signIn(w, r)
		default:
			methodNotAllowed(w, "GET, POST")
		}
	case signOutPath:
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
			return
		}
		s.signOut(w, r)
	case "/workspace/issues/new", "/workspace/issues":
		if s.reports == nil {
			http.NotFound(w, r)
			return
		}
		s.report(w, r)
	case projectsPath:
		s.projectChooser(w, r, "", "")
	case apiTokensPath:
		s.apiTokens(w, r, false)
	case apiTokenRevokePath:
		s.apiTokens(w, r, true)
	case readinessPath:
		s.readinessProbe(w, r)
	case installationPath:
		s.administratorOnly(w, r, s.installationInformation)
	case checkInstallationPath:
		s.administratorOnly(w, r, s.checkInstallation)
	case databaseStatisticsPath:
		s.administratorOnly(w, r, s.databaseStatistics)
	case "/view.php", "/bug_view_page.php", "/file_download.php", "/view_all_bug_page.php":
		s.legacyLink(w, r, path)
	case workspacePath:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		s.workspace(w, r)
	default:
		if projectID, found := routeID(path, projectsPath, selectProject, false); found {
			s.projectChooser(w, r, selectProject, projectID)
			return
		}
		if projectID, found := routeID(path, projectsPath, selectProjectFilterScope, false); found {
			s.projectChooser(w, r, selectProjectFilterScope, projectID)
			return
		}
		if projectID, found := routeID(path, reportOptionsPath, "report-options", true); found {
			s.projectReportOptions(w, r, projectID)
			return
		}
		if s.handleAdminRoute(w, r, path) {
			return
		}
		if s.handleAccountAdminRoute(w, r, path) {
			return
		}
		if s.handleSettingsAdminRoute(w, r, path) {
			return
		}
		if s.handleNamedViewsRoute(w, r, path) {
			return
		}
		if s.handleCSVExportRoute(w, r, path) {
			return
		}
		if s.handleAccountRecoveryRoute(w, r, path) {
			return
		}
		if s.handleAccountPreferencesRoute(w, r, path) {
			return
		}
		if s.queueFilterRoutes != nil && s.queueFilterRoutes(w, r) {
			return
		}
		http.NotFound(w, r)
	}
}

// UR-266-0 and SR-323-0
func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	body, ok := s.readForm(w, r)
	if !ok {
		return
	}
	values, err := url.ParseQuery(body)
	if r.URL.RawQuery != "" || r.URL.ForceQuery || err != nil || len(values) != 2 ||
		!validField(values["username"]) || !validField(values["password"]) {
		http.Error(w, "Invalid sign-in request.", http.StatusBadRequest)
		return
	}
	token, accepted, err := s.sessions.Begin(values.Get("username"), values.Get("password"), requestSession(r))
	if err != nil {
		http.Error(w, "Sign-in unavailable.", http.StatusInternalServerError)
		return
	}
	if !accepted {
		renderSignIn(w, true)
		return
	}
	http.SetCookie(w, sessionHeader(token, false))
	http.Redirect(w, r, workspacePath, http.StatusSeeOther)
}

// UR-266-0 requires an empty, same-origin logout before session mutation.
func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	body, ok := s.readForm(w, r)
	if !ok {
		return
	}
	if body != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "Invalid sign-out request.", http.StatusBadRequest)
		return
	}
	s.sessions.End(requestSession(r))
	http.SetCookie(w, sessionHeader("", true))
	http.Redirect(w, r, signInPath, http.StatusSeeOther)
}

func (s *Server) readForm(w http.ResponseWriter, r *http.Request) (string, bool) {
	if origins := r.Header.Values("Origin"); len(origins) != 1 || origins[0] != s.origin {
		http.Error(w, "Request origin not allowed.", http.StatusForbidden)
		return "", false
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/x-www-form-urlencoded" ||
		(len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "UTF-8"))) {
		http.Error(w, "Submit the sign-in form.", http.StatusUnsupportedMediaType)
		return "", false
	}
	var body []byte
	if r.Body != nil {
		body, err = io.ReadAll(io.LimitReader(r.Body, maxFormBytes+1))
	}
	if len(body) > maxFormBytes {
		http.Error(w, "Sign-in form too large.", http.StatusRequestEntityTooLarge)
		return "", false
	}
	if err != nil {
		message := "Invalid sign-in request."
		if r.URL.EscapedPath() == signOutPath {
			message = "Invalid sign-out request."
		}
		http.Error(w, message, http.StatusBadRequest)
		return "", false
	}
	return string(body), true
}

func validField(values []string) bool {
	return len(values) == 1 && utf8.ValidString(values[0]) && !strings.ContainsRune(values[0], 0)
}

func requestSession(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func sessionHeader(token string, remove bool) *http.Cookie {
	cookie := &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
	if remove {
		cookie.MaxAge = -1
		cookie.Expires = time.Unix(1, 0).UTC()
	}
	return cookie
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
}

func renderSignIn(w http.ResponseWriter, failed bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if failed {
		w.WriteHeader(http.StatusUnauthorized)
	}
	_ = signInTemplate.Execute(w, failed)
}
