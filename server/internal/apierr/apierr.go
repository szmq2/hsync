package apierr

import "fmt"

// Error is a protocol-level error that maps directly to the HTTP error envelope
// described in protocol/v1.md.
type Error struct {
	Status  int
	Code    string
	Message string
	Details any
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

func WithDetails(status int, code, message string, details any) *Error {
	return &Error{Status: status, Code: code, Message: message, Details: details}
}

func BadRequest(message string) *Error {
	return New(400, "invalid_request", message)
}

func Unauthorized(code, message string) *Error {
	return New(401, code, message)
}

func Forbidden(code, message string) *Error {
	return New(403, code, message)
}

func NotFound(message string) *Error {
	return New(404, "not_found", message)
}

func Conflict(code, message string, details any) *Error {
	return WithDetails(409, code, message, details)
}

func Unprocessable(code, message string, details any) *Error {
	return WithDetails(422, code, message, details)
}
