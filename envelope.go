package opengo

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Renderer builds the JSON bodies for success and error responses.
// EnterpriseRenderer produces the default APIResponse envelope.
// Set Config.Renderer to choose a different response format.
type Renderer interface {
	RenderSuccess(c *Context, status int, message string, data, meta any) any
	RenderError(c *Context, e *Error) any
}

// APIResponse is the standard enterprise envelope.
type APIResponse struct {
	Success        bool         `json:"success"`
	StatusCode     int          `json:"statusCode"`
	ErrorCode      *string      `json:"errorCode,omitempty"`
	Message        string       `json:"message"`
	Data           any          `json:"data"`
	Meta           any          `json:"meta"`
	Error          *string      `json:"error"`
	Errors         []FieldError `json:"errors,omitempty"`
	Guidance       any          `json:"guidance,omitempty"`
	Path           string       `json:"path"`
	Method         string       `json:"method"`
	Timestamp      string       `json:"timestamp"`
	Version        string       `json:"version,omitempty"`
	RequestID      string       `json:"requestId,omitempty"`
	CorrelationID  string       `json:"correlationId,omitempty"`
	TraceID        string       `json:"traceId,omitempty"`
	Environment    string       `json:"environment,omitempty"`
	InstanceID     string       `json:"instanceId,omitempty"`
	IdempotencyKey string       `json:"idempotencyKey,omitempty"`
	ResponseTime   string       `json:"responseTime,omitempty"`
}

// EnterpriseRenderer renders APIResponse using the app's Config metadata.
type EnterpriseRenderer struct{}

const timestampLayout = "2006-01-02T15:04:05.000Z"

func (EnterpriseRenderer) base(c *Context, status int) APIResponse {
	id := c.Identity()
	cfg := &c.app.config
	return APIResponse{
		StatusCode:     status,
		Path:           c.req.URL.Path,
		Method:         c.req.Method,
		Timestamp:      time.Now().UTC().Format(timestampLayout),
		Version:        cfg.Version,
		RequestID:      id.RequestID,
		CorrelationID:  id.CorrelationID,
		TraceID:        id.TraceID,
		Environment:    cfg.Environment,
		InstanceID:     cfg.InstanceID,
		IdempotencyKey: strings.TrimSpace(c.req.Header.Get("Idempotency-Key")),
		ResponseTime:   strconv.FormatInt(time.Since(c.start).Milliseconds(), 10) + "ms",
	}
}

func (r EnterpriseRenderer) RenderSuccess(c *Context, status int, message string, data, meta any) any {
	env := r.base(c, status)
	env.Success = true
	env.Message = message
	env.Data = normalizeData(data)
	env.Meta = meta
	return env
}

func (r EnterpriseRenderer) RenderError(c *Context, e *Error) any {
	env := r.base(c, e.Status)
	code := e.Code
	msg := e.Message
	env.ErrorCode = &code
	env.Message = msg
	env.Error = &msg
	env.Errors = e.Fields
	env.Guidance = e.Guidance
	return env
}

// MinimalRenderer writes {"data":…,"meta":…} and {"error":{…}} bodies.
type MinimalRenderer struct{}

func (MinimalRenderer) RenderSuccess(_ *Context, _ int, _ string, data, meta any) any {
	out := map[string]any{"data": normalizeData(data)}
	if meta != nil {
		out["meta"] = meta
	}
	return out
}

func (MinimalRenderer) RenderError(c *Context, e *Error) any {
	body := map[string]any{"code": e.Code, "message": e.Message}
	if len(e.Fields) > 0 {
		body["fields"] = e.Fields
	}
	if id := c.RequestID(); id != "" {
		body["requestId"] = id
	}
	return map[string]any{"error": body}
}

// Empty is the payload for mutation endpoints with no body; it encodes as null.
type Empty struct{}

// MarshalJSON encodes Empty as JSON null.
func (Empty) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

func normalizeData(data any) any {
	switch data.(type) {
	case Empty, *Empty:
		return nil
	}
	return data
}

// PageMeta is the pagination block rendered under meta.pagination.
// Set Page for offset pagination or StartCursor/EndCursor for cursor pagination.
type PageMeta struct {
	Type            string `json:"type"` // "offset" | "cursor"
	Page            int    `json:"page,omitempty"`
	Limit           int    `json:"limit"`
	TotalCount      *int64 `json:"totalCount,omitempty"`
	TotalPages      *int   `json:"totalPages,omitempty"`
	HasNextPage     bool   `json:"hasNextPage"`
	HasPreviousPage bool   `json:"hasPreviousPage"`
	StartCursor     string `json:"startCursor,omitempty"`
	EndCursor       string `json:"endCursor,omitempty"`
	SortBy          string `json:"sortBy,omitempty"`
	SortOrder       string `json:"sortOrder,omitempty"`
}

// OffsetPage builds offset pagination meta from page (1-based), limit and total.
func OffsetPage(page, limit int, total int64) PageMeta {
	if page < 1 {
		page = 1
	}
	m := PageMeta{Type: "offset", Page: page, Limit: limit, TotalCount: &total}
	if limit > 0 {
		pages := int((total + int64(limit) - 1) / int64(limit))
		m.TotalPages = &pages
		m.HasNextPage = page < pages
	}
	m.HasPreviousPage = page > 1
	return m
}

// CursorPage builds cursor pagination meta.
func CursorPage(limit int, start, end string, hasNext, hasPrev bool) PageMeta {
	return PageMeta{Type: "cursor", Limit: limit, StartCursor: start, EndCursor: end,
		HasNextPage: hasNext, HasPreviousPage: hasPrev}
}

func (m PageMeta) normalize() PageMeta {
	if m.Type == "" {
		if m.StartCursor != "" || m.EndCursor != "" {
			m.Type = "cursor"
		} else {
			m.Type = "offset"
		}
	}
	return m
}

// Page is a typed list result for opengo.Handle: return it from a use case
// adapter and the list is rendered with meta.pagination.
type Page[T any] struct {
	Items []T
	Meta  PageMeta
}

// Respond implements Responder.
func (p Page[T]) Respond(c *Context, _ int, _ string) error {
	items := p.Items
	if items == nil {
		items = []T{}
	}
	return c.Paginated(items, p.Meta)
}

var _ json.Marshaler = Empty{}
