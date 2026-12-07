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

	"mantisbtmodern.local/pilot/internal/identity"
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
<body><main><h1>Sign in</h1>{{if .Failed}}<p role="alert">Sign-in failed.</p>{{end}}
<form method="post" action="{{.Action}}">
{{if .ReportProof}}<input type="hidden" name="report_intent" value="{{.ReportProof}}">{{end}}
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
	issueNotes           IssueNotesReader
	noteCreate           *noteCreateHandler
	noteEdit             *noteEditHandler
	noteVisibility       *noteVisibilityHandler
	noteDelete           *noteDeleteHandler
	noteRevisions        RehearsalNoteRevisionReader
	issueAttachments     IssueAttachmentReader
	attachmentUpload     *attachmentUploadHandler
	attachmentRemove     *attachmentRemoveHandler
	relationships        *relationshipHandler
	triageRuns           *triageRunHandler
	numericJump          *numericJumpHandler
	reportContinuation   *reportContinuation
}

func New(sessions *identity.Service, authority, origin string) *Server {
	s := &Server{sessions: sessions, authority: authority, origin: origin}
	sessions.OnSessionEnd(s.navigation.remove)
	return s
}

// ServeHTTP checks the actual TLS listener and canonical authority before routing.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.TLS == nil || r.Host != s.authority {
		http.Error(w, "Invalid request authority.", http.StatusBadRequest)
		return
	}
	if s.triageRuns != nil && s.routeRehearsalTriage(w, r) {
		return
	}
	if s.relationships != nil {
		if route, found := relationshipSegments(r.RequestURI); found {
			s.rehearsalRelationship(w, r, route)
			return
		}
	}
	if issue, note, found := attachmentUploadSegments(r.RequestURI); found && s.attachmentUpload != nil {
		s.rehearsalAttachmentUpload(w, r, issue, note)
		return
	}
	if issue, attachment, found := attachmentResourceSegments(r.RequestURI, attachmentRemoveSuffix); found && s.attachmentRemove != nil {
		s.rehearsalAttachmentRemoval(w, r, issue, attachment)
		return
	}
	if issue, attachment, found := attachmentResourceSegments(r.RequestURI, "/content"); found && s.issueAttachments != nil {
		s.rehearsalIssueAttachment(w, r, issue, attachment)
		return
	}
	if issue, note, found := issueNoteEditSegments(r.RequestURI); found && s.noteEdit != nil {
		s.rehearsalNoteEdit(w, r, issue, note)
		return
	}
	if issue, note, found := noteMutationSegments(r.RequestURI, noteVisibilitySuffix); found && s.noteVisibility != nil {
		s.rehearsalNoteVisibility(w, r, issue, note)
		return
	}
	if issue, note, found := noteMutationSegments(r.RequestURI, noteDeleteSuffix); found && s.noteDelete != nil {
		s.rehearsalNoteDelete(w, r, issue, note)
		return
	}
	if issue, note, found := noteMutationSegments(r.RequestURI, noteRevisionsSuffix); found && s.noteRevisions != nil {
		s.rehearsalNoteRevisions(w, r, issue, note)
		return
	}
	if rawID, found := issueNotesSegment(r.RequestURI); found && (s.issueNotes != nil || s.noteCreate != nil) {
		s.rehearsalIssueNotes(w, r, rawID)
		return
	}
	if rawID, found := issueDetailSegment(r.RequestURI); found {
		s.issueDetail(w, r, rawID)
		return
	}
	path := r.URL.EscapedPath()
	switch path {
	case signInPath:
		s.signInRoute(w, r, false)
	case reportSignInPath:
		if s.reportContinuation == nil || s.reports == nil {
			http.NotFound(w, r)
			return
		}
		s.signInRoute(w, r, true)
	case signOutPath:
		if r.Method != http.MethodPost {
			methodNotAllowed(w, "POST")
			return
		}
		s.signOut(w, r)
	case reportEntryPath:
		s.reportEntry(w, r)
	case "/workspace/issues/new", "/workspace/issues":
		if s.reports == nil {
			http.NotFound(w, r)
			return
		}
		s.report(w, r)
	case numericJumpPath:
		if s.numericJump == nil {
			http.NotFound(w, r)
			return
		}
		s.rehearsalNumericJump(w, r)
	case projectsPath:
		s.projectChooser(w, r, false, "")
	case workspacePath:
		if r.Method != http.MethodGet {
			methodNotAllowed(w, "GET")
			return
		}
		s.workspace(w, r)
	default:
		if projectID, found := routeID(path, projectsPath, "select", false); found {
			s.projectChooser(w, r, true, projectID)
			return
		}
		if projectID, found := routeID(path, reportOptionsPath, "report-options", true); found {
			s.projectReportOptions(w, r, projectID)
			return
		}
		if s.queueFilterRoutes != nil && s.queueFilterRoutes(w, r) {
			return
		}
		http.NotFound(w, r)
	}
}

func (s *Server) signInRoute(w http.ResponseWriter, r *http.Request, resume bool) {
	switch r.Method {
	case http.MethodGet:
		if resume && (r.URL.RawQuery != "" || r.URL.ForceQuery) {
			http.Error(w, "Invalid sign-in request.", http.StatusBadRequest)
			return
		}
		var reportProof string
		if resume {
			reportProof = s.reportIntentProof(r)
		}
		renderSignIn(w, false, r.URL.EscapedPath(), reportProof)
	case http.MethodPost:
		s.signIn(w, r, resume)
	default:
		methodNotAllowed(w, "GET, POST")
	}
}

// UR-266-0 and SR-323-0 govern ordinary sign-in. Only the dedicated report
// continuation route can submit the additional browser intent proof.
func (s *Server) signIn(w http.ResponseWriter, r *http.Request, resume bool) {
	body, ok := s.readForm(w, r)
	if !ok {
		return
	}
	values, err := url.ParseQuery(body)
	proof, proofSubmitted := values["report_intent"]
	if r.URL.RawQuery != "" || r.URL.ForceQuery || err != nil ||
		(len(values) != 2 && !(resume && len(values) == 3 && proofSubmitted)) ||
		(proofSubmitted && (!resume || !validField(proof))) ||
		!validField(values["username"]) || !validField(values["password"]) {
		http.Error(w, "Invalid sign-in request.", http.StatusBadRequest)
		return
	}
	var reportProof string
	if resume && proofSubmitted && equalSignature(proof[0], s.reportIntentProof(r)) {
		reportProof = proof[0]
	}
	token, accepted, err := s.sessions.Begin(values.Get("username"), values.Get("password"), requestSession(r))
	if err != nil {
		http.Error(w, "Sign-in unavailable.", http.StatusInternalServerError)
		return
	}
	if !accepted {
		// A failed submission may keep its own proof. Only GET may issue one
		// for the browser's current report cookie.
		action := signInPath
		if reportProof != "" {
			action = reportSignInPath
		}
		renderSignIn(w, true, action, reportProof)
		return
	}
	http.SetCookie(w, sessionHeader(token, false))
	if reportProof != "" {
		if destination, resumed := s.reportContinuation.consume(r, w); resumed {
			http.Redirect(w, r, destination, http.StatusSeeOther)
			return
		}
	}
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

func renderSignIn(w http.ResponseWriter, failed bool, action, reportProof string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if failed {
		w.WriteHeader(http.StatusUnauthorized)
	}
	_ = signInTemplate.Execute(w, struct {
		Failed              bool
		Action, ReportProof string
	}{Failed: failed, Action: action, ReportProof: reportProof})
}
