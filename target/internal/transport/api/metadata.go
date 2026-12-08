package api

import (
	"crypto/rand"
	"net/http"
)

const (
	defaultNativeVersion = "2.30.0-dev"
	nativeCacheControl   = "no-store, no-cache, must-revalidate, max-age=0"
)

// nativeMetadata runs ahead of token authentication, so offline requests do
// not look up or touch a token and intentionally carry no service version.
func (s *Server) nativeMetadata(w http.ResponseWriter, r *http.Request) bool {
	header := w.Header()
	header.Set("Cache-Control", nativeCacheControl) // SR-389 c:838be91a
	header.Set("X-Request-Id", rand.Text())
	if s.options.Offline { // SR-389 c:34d754e2
		header.Del("X-Mantis-Version")
		WriteError(w, r, http.StatusServiceUnavailable, "service_offline", "Mantis Offline", nil)
		return false
	}
	header.Set("X-Mantis-Version", s.options.Version)
	return true
}
