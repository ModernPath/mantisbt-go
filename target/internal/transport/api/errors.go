package api

import (
	"net/http"
	"reflect"
)

type errorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Fields  any    `json:"fields,omitempty"`
}

// WriteError writes the native error contract. A request identifier is an HTTP
// header only. Field details, when present, belong to the submitted request.
// SR-391 c:e0432922 the closed code list and {"code","message"} body.
func WriteError(w http.ResponseWriter, _ *http.Request, status int, code, message string, fields any) {
	switch code {
	case "invalid_request", "validation_failed", "unauthenticated", "account_disabled", "account_protected",
		"insufficient_scope", "not_found", "method_not_allowed", "conflict", "service_offline", "api_disabled", "unavailable":
	default:
		status, code, message, fields = http.StatusServiceUnavailable, "unavailable", "Service unavailable.", nil
	}
	details := reflect.ValueOf(fields)
	if (details.Kind() == reflect.Slice || details.Kind() == reflect.Map) && details.Len() == 0 {
		fields = nil
	}
	writeJSON(w, status, errorResponse{Code: code, Message: message, Fields: fields})
}
