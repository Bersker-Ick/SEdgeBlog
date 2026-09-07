// Package apierr defines the existing public HTTP error envelope.
package apierr

type Error struct {
	Status  int
	Code    string
	Message string
	Details any
}

func (e *Error) Error() string     { return e.Message }
func (e *Error) HTTPStatus() int   { return e.Status }
func (e *Error) ErrorCode() string { return e.Code }
func (e *Error) ErrorDetails() any { return e.Details }
func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}
