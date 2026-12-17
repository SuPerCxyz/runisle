package platform

import "net/http"

type Error struct {
	Code      string
	Message   string
	Status    int
	Retryable bool
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func Invalid(message string) *Error {
	return &Error{"INVALID_ARGUMENT", message, http.StatusBadRequest, false}
}
func Unauthorized() *Error {
	return &Error{"AUTH_REQUIRED", "Valid credentials are required.", http.StatusUnauthorized, false}
}
func Forbidden() *Error {
	return &Error{"FORBIDDEN", "This action is not permitted.", http.StatusForbidden, false}
}
func NotFound() *Error {
	return &Error{"NOT_FOUND", "The resource is unavailable.", http.StatusNotFound, false}
}
func StaleVersion() *Error {
	return &Error{"STALE_VERSION", "The resource version has changed.", http.StatusConflict, false}
}
func Unsupported(message string) *Error {
	return &Error{"UNSUPPORTED_CAPABILITY", message, http.StatusUnprocessableEntity, false}
}
func RetiredImageOperation() *Error {
	return &Error{"FEATURE_DISABLED", "Base image registration is restricted to the administrator REST API.", http.StatusGone, false}
}
func GuestIngressDisabled() *Error {
	return &Error{"FEATURE_DISABLED", "Guest port mappings and preview listeners are disabled. Use platform execution, terminal, files or test artifacts.", http.StatusGone, false}
}
func conflicts(code, message string) *Error { return &Error{code, message, http.StatusConflict, false} }
