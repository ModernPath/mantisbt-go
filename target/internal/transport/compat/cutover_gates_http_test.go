package compat_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mantisbtmodern.local/pilot/internal/identity"
	"mantisbtmodern.local/pilot/internal/issues"
	"mantisbtmodern.local/pilot/internal/reporting"
	"mantisbtmodern.local/pilot/internal/transport/compat"
)

type stubCompatTokens struct{}

func (stubCompatTokens) Authenticate(_ context.Context, value string) (identity.Principal, error) {
	switch value {
	case "tok-cohort":
		return identity.Principal{Username: "alice", Token: identity.Token{ID: "t1", OwnerID: "actor-a"}}, nil
	case "tok-other":
		return identity.Principal{Username: "bob", Token: identity.Token{ID: "t2", OwnerID: "actor-b"}}, nil
	default:
		return identity.Principal{}, identity.ErrTokenNotFound
	}
}

type stubCompatScope struct{}

func (stubCompatScope) Authorize(context.Context, identity.Token, identity.Operation, string) error {
	return nil
}

type stubCompatReader struct{}

func (stubCompatReader) ReadIssue(_ context.Context, _ string, id string) (issues.Details, error) {
	return issues.Details{ID: id, Summary: "Read OK", Status: "new", Project: issues.IssueProject{ID: "p1", Name: "P1"}}, nil
}

type stubCompatQueue struct{}

func (stubCompatQueue) ReadQueue(context.Context, reporting.Request) (reporting.Queue, error) {
	return reporting.Queue{}, nil
}

func TestCompatWriteFenceAndCohortGate(t *testing.T) {
	const authority = "pilot.test:8443"
	future := time.Now().Add(24 * time.Hour)
	consumers := map[string]time.Time{"c1": future}

	// 1. WriteFence blocks REST POST and SOAP mc_issue_add (503), allows REST GET and SOAP mc_issue_get (200).
	fenced := compat.New(stubCompatTokens{}, stubCompatScope{}, stubCompatReader{}, nil, stubCompatQueue{}, authority, compat.Config{
		Enabled:    true,
		Consumers:  consumers,
		WriteFence: true,
	}, time.Now)

	rPost := httptest.NewRequest(http.MethodPost, "https://"+authority+"/api/rest/issues", strings.NewReader(`{"summary":"x"}`))
	rPost.TLS = &tls.ConnectionState{}
	rPost.Header.Set("Authorization", "Bearer tok-cohort")
	rPost.Header.Set("X-Mantis-Consumer", "c1")
	wPost := httptest.NewRecorder()
	fenced.ServeHTTP(wPost, rPost)
	if wPost.Code != http.StatusServiceUnavailable {
		t.Fatalf("compat write fence REST POST: got %d, want 503 (%s)", wPost.Code, wPost.Body.String())
	}

	rGet := httptest.NewRequest(http.MethodGet, "https://"+authority+"/api/rest/issues/iss-1", nil)
	rGet.TLS = &tls.ConnectionState{}
	rGet.Header.Set("Authorization", "Bearer tok-cohort")
	rGet.Header.Set("X-Mantis-Consumer", "c1")
	wGet := httptest.NewRecorder()
	fenced.ServeHTTP(wGet, rGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("compat write fence REST GET: got %d, want 200 (%s)", wGet.Code, wGet.Body.String())
	}

	soapGet := `<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/"><soapenv:Body><mc_issue_get><username>tok-cohort</username><password>tok-cohort</password><issue_id>iss-1</issue_id></mc_issue_get></soapenv:Body></soapenv:Envelope>`
	rSoapGet := httptest.NewRequest(http.MethodPost, "https://"+authority+"/api/soap/mantisconnect", strings.NewReader(soapGet))
	rSoapGet.TLS = &tls.ConnectionState{}
	rSoapGet.Header.Set("X-Mantis-Consumer", "c1")
	rSoapGet.Header.Set("Authorization", "Bearer tok-cohort")
	wSoapGet := httptest.NewRecorder()
	fenced.ServeHTTP(wSoapGet, rSoapGet)
	if wSoapGet.Code != http.StatusOK {
		t.Fatalf("compat write fence SOAP mc_issue_get: got %d, want 200 (%s)", wSoapGet.Code, wSoapGet.Body.String())
	}

	// 2. CohortGate blocks non-cohort actor-b on REST POST (403), allows SOAP mc_issue_get read (200).
	piloted := compat.New(stubCompatTokens{}, stubCompatScope{}, stubCompatReader{}, nil, stubCompatQueue{}, authority, compat.Config{
		Enabled:    true,
		Consumers:  consumers,
		CohortGate: func(actorID string) bool { return actorID == "actor-a" },
	}, time.Now)

	rOtherPost := httptest.NewRequest(http.MethodPost, "https://"+authority+"/api/rest/issues", strings.NewReader(`{"summary":"x"}`))
	rOtherPost.TLS = &tls.ConnectionState{}
	rOtherPost.Header.Set("Authorization", "Bearer tok-other")
	rOtherPost.Header.Set("X-Mantis-Consumer", "c1")
	wOtherPost := httptest.NewRecorder()
	piloted.ServeHTTP(wOtherPost, rOtherPost)
	if wOtherPost.Code != http.StatusForbidden {
		t.Fatalf("compat cohort non-cohort REST POST: got %d, want 403 (%s)", wOtherPost.Code, wOtherPost.Body.String())
	}

	soapGetOther := `<soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/"><soapenv:Body><mc_issue_get><username>tok-other</username><password>tok-other</password><issue_id>iss-1</issue_id></mc_issue_get></soapenv:Body></soapenv:Envelope>`
	rSoapOther := httptest.NewRequest(http.MethodPost, "https://"+authority+"/api/soap/mantisconnect", strings.NewReader(soapGetOther))
	rSoapOther.TLS = &tls.ConnectionState{}
	rSoapOther.Header.Set("X-Mantis-Consumer", "c1")
	rSoapOther.Header.Set("Authorization", "Bearer tok-other")
	wSoapOther := httptest.NewRecorder()
	piloted.ServeHTTP(wSoapOther, rSoapOther)
	if wSoapOther.Code != http.StatusOK {
		t.Fatalf("compat cohort non-cohort SOAP mc_issue_get: got %d, want 200 (%s)", wSoapOther.Code, wSoapOther.Body.String())
	}
}
