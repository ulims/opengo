package opengo

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// Public error codes written to the envelope's errorCode field.
// See NormalizeErrorCode for supported legacy aliases.
const (
	CodeValidationFailed     = "VALIDATION_FAILED"
	CodeUnauthorized         = "UNAUTHORIZED"
	CodeForbidden            = "FORBIDDEN"
	CodeNotFound             = "NOT_FOUND"
	CodeRouteNotFound        = "ROUTE_NOT_FOUND"
	CodeMethodNotAllowed     = "METHOD_NOT_ALLOWED"
	CodeNotAcceptable        = "NOT_ACCEPTABLE"
	CodeConflict             = "CONFLICT"
	CodeBusinessRule         = "BUSINESS_RULE_VIOLATION"
	CodePayloadTooLarge      = "PAYLOAD_TOO_LARGE"
	CodeUnsupportedMediaType = "UNSUPPORTED_MEDIA_TYPE"
	CodeTooManyRequests      = "TOO_MANY_REQUESTS"
	CodeInternal             = "INTERNAL_SERVER_ERROR"
	CodeExternalService      = "EXTERNAL_SERVICE_ERROR"
	CodeServiceUnavailable   = "SERVICE_UNAVAILABLE"
	CodeTimeout              = "REQUEST_TIMEOUT"
	CodeClientClosed         = "CLIENT_CLOSED_REQUEST"
)

// StatusClientClosedRequest is the non-standard status (nginx 499) recorded
// when the client goes away before a response is written. Nothing is sent.
const StatusClientClosedRequest = 499

// FieldError is a field-scoped validation or business-rule failure, rendered
// in the envelope's errors[] array.
type FieldError struct {
	Field   string `json:"field"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message"`
}

// Error is the framework's HTTP error. Handlers return it (or any error that
// Config.ErrorMapper translates into it); the app renders it once, centrally.
type Error struct {
	Status   int
	Code     string
	Message  string
	Fields   []FieldError
	Guidance any   // optional client navigation hints, rendered as "guidance"
	Internal error // never rendered; logged for 5xx

	head *errHead // pre-encoded envelope head (framework sentinels only)
}

// errHead is the fixed start of an error envelope, from `{"success":false`
// through `"error":"…"`, with the values it was encoded from so a copy whose
// message or code changed never reuses it.
type errHead struct {
	status        int
	code, message string
	b             []byte
}

// precomputed fills in e's envelope head. Only called at package init, so
// the head is never written concurrently.
func precomputed(e *Error) *Error {
	b := []byte(`{"success":false,"statusCode":`)
	b = strconv.AppendInt(b, int64(e.Status), 10)
	b = append(b, `,"errorCode":`...)
	b = appendJSONString(b, e.Code)
	b = append(b, `,"message":`...)
	b = appendJSONString(b, e.Message)
	b = append(b, `,"data":null,"meta":null,"error":`...)
	b = appendJSONString(b, e.Message)
	e.head = &errHead{status: e.Status, code: e.Code, message: e.Message, b: b}
	return e
}

// cachedHead returns the pre-encoded head when it exactly matches what
// writeEnterprise would encode, else nil.
func (e *Error) cachedHead(status int, ok bool, message string, data, meta any) []byte {
	if e == nil || ok || e.head == nil || data != nil || meta != nil ||
		len(e.Fields) > 0 || e.Guidance != nil {
		return nil
	}
	h := e.head
	if h.status != status || h.code != e.Code || h.message != message || h.message != e.Message {
		return nil
	}
	return h.b
}

// NewError builds an *Error. code is normalized (legacy names accepted).
func NewError(status int, code, message string) *Error {
	if message == "" {
		message = http.StatusText(status)
	}
	return &Error{Status: status, Code: NormalizeErrorCode(code), Message: message}
}

func (e *Error) Error() string {
	if e.Internal != nil {
		return e.Message + ": " + e.Internal.Error()
	}
	return e.Message
}

// Unwrap exposes the internal cause to errors.Is / errors.As.
func (e *Error) Unwrap() error { return e.Internal }

// clone returns a shallow copy so sentinel errors are never mutated.
func (e *Error) clone() *Error {
	c := *e
	if len(e.Fields) > 0 {
		c.Fields = append([]FieldError(nil), e.Fields...)
	}
	return &c
}

// WithInternal returns a copy carrying cause (logged, never sent to clients).
func (e *Error) WithInternal(cause error) *Error {
	c := e.clone()
	c.Internal = cause
	return c
}

// WithFields returns a copy with extra field errors appended.
func (e *Error) WithFields(fields ...FieldError) *Error {
	c := e.clone()
	c.Fields = append(c.Fields, fields...)
	return c
}

// WithGuidance returns a copy with client guidance attached.
func (e *Error) WithGuidance(g any) *Error {
	c := e.clone()
	c.Guidance = g
	return c
}

// WithMessage returns a copy with a new public message.
func (e *Error) WithMessage(msg string) *Error {
	c := e.clone()
	c.Message = msg
	return c
}

// Constructors for common API errors.

func Validation(message string) *Error {
	return NewError(http.StatusBadRequest, CodeValidationFailed, message)
}

func ValidationFields(message string, fields ...FieldError) *Error {
	e := Validation(message)
	e.Fields = fields
	return e
}

func Unauthorized(message string) *Error {
	return NewError(http.StatusUnauthorized, CodeUnauthorized, message)
}

func Forbidden(message string) *Error {
	return NewError(http.StatusForbidden, CodeForbidden, message)
}

// NotFound renders "<resource> with id <id> not found".
func NotFound(resource, id string) *Error {
	return NewError(http.StatusNotFound, CodeNotFound, fmt.Sprintf("%s with id %s not found", resource, id))
}

// NotFoundMessage returns a 404 with a caller-authored message.
func NotFoundMessage(message string) *Error {
	return NewError(http.StatusNotFound, CodeNotFound, message)
}

func Conflict(message string) *Error {
	return NewError(http.StatusConflict, CodeConflict, message)
}

func BusinessRule(message string) *Error {
	return NewError(http.StatusUnprocessableEntity, CodeBusinessRule, message)
}

func TooManyRequests(message string) *Error {
	return NewError(http.StatusTooManyRequests, CodeTooManyRequests, message)
}

func Internal(message string) *Error {
	return NewError(http.StatusInternalServerError, CodeInternal, message)
}

// External names the upstream service in the message (502).
func External(service, message string) *Error {
	return NewError(http.StatusBadGateway, CodeExternalService, service+": "+message)
}

func ServiceUnavailable(message string) *Error {
	return NewError(http.StatusServiceUnavailable, CodeServiceUnavailable, message)
}

// Sentinel errors produced by the framework itself. Compare with errors.Is.
var (
	ErrRouteNotFound    = precomputed(NewError(http.StatusNotFound, CodeRouteNotFound, "The requested endpoint was not found"))
	ErrMethodNotAllowed = precomputed(NewError(http.StatusMethodNotAllowed, CodeMethodNotAllowed, "Method not allowed for this endpoint"))
	ErrBodyRequired     = precomputed(Validation("Request body is required"))
	ErrPayloadTooLarge  = precomputed(NewError(http.StatusRequestEntityTooLarge, CodePayloadTooLarge, "Request body is too large"))
	ErrUnsupportedMedia = precomputed(NewError(http.StatusUnsupportedMediaType, CodeUnsupportedMediaType, "Unsupported Content-Type"))
	ErrTimeout          = precomputed(NewError(http.StatusGatewayTimeout, CodeTimeout, "The request timed out"))
	ErrClientClosed     = precomputed(NewError(StatusClientClosedRequest, CodeClientClosed, "Client closed request"))
	ErrInternal         = precomputed(Internal("Internal server error"))
)

// Is lets errors.Is match framework sentinels by status and code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok {
		return false
	}
	return e.Status == t.Status && e.Code == t.Code
}

// NormalizeErrorCode maps known legacy domain and RPC error names to
// opengo's public error codes. Unknown codes pass through.
func NormalizeErrorCode(code string) string {
	switch strings.TrimSpace(code) {
	case "UnauthorizedDomainException", "UnauthorizedException", "Unauthorized":
		return CodeUnauthorized
	case "ForbiddenDomainException", "ForbiddenException", "Forbidden", "FORBIDDEN_ACTION":
		return CodeForbidden
	case "ResourceNotFoundException", "NotFoundException":
		return CodeNotFound
	case "DomainValidationException", "BadRequestException", "Validation failed":
		return CodeValidationFailed
	case "ConflictDomainException":
		return CodeConflict
	case "BusinessRuleException", "UnprocessableEntityException":
		return CodeBusinessRule
	case "ExternalServiceException":
		return CodeExternalService
	case "TooManyRequestsException":
		return CodeTooManyRequests
	case "ServiceUnavailableException", "SERVICE_HANDLER_UNAVAILABLE":
		return CodeServiceUnavailable
	case "InternalServerError", "":
		return CodeInternal
	default:
		return code
	}
}

// AsError converts any error into an *Error using the built-in rules:
//  1. an *Error anywhere in the chain is used as-is;
//  2. context deadline / cancellation become 504 / 499;
//  3. *http.MaxBytesError becomes 413;
//  4. anything else becomes a 500 that hides the cause from clients.
//
// Configure application-specific mapping with Config.ErrorMapper.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return fallbackError(err)
}

func fallbackError(err error) *Error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return ErrTimeout.WithInternal(err)
	case errors.Is(err, context.Canceled):
		return ErrClientClosed.WithInternal(err)
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return ErrPayloadTooLarge.WithInternal(err)
	}
	return ErrInternal.WithInternal(err)
}
