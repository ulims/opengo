package opengo

// ErrorType classifies recorded errors. Types can be combined as a bit mask.
type ErrorType uint8

const (
	// ErrorTypePrivate marks errors meant for internal reporting.
	ErrorTypePrivate ErrorType = 1 << iota
	// ErrorTypePublic marks errors the application considers safe to report.
	ErrorTypePublic
	// ErrorTypeBind marks errors involving request binding or validation.
	ErrorTypeBind
)

// RecordedError holds an error and optional application metadata.
type RecordedError struct {
	Err  error
	Type ErrorType
	Meta any
}

// RecordError adds err to this request's error list. Use Context.Error or
// return an error from the handler when the framework should render it.
// Nil errors are ignored and a zero type defaults to ErrorTypePrivate.
func (c *Context) RecordError(err error, kind ErrorType, meta any) {
	if err == nil {
		return
	}
	if kind == 0 {
		kind = ErrorTypePrivate
	}
	c.recorded = append(c.recorded, RecordedError{Err: err, Type: kind, Meta: meta})
}

// RecordedErrors returns a snapshot in recording order. A zero mask selects
// all entries. Otherwise an entry must match at least one type in the mask.
func (c *Context) RecordedErrors(mask ErrorType) []RecordedError {
	var out []RecordedError
	for _, entry := range c.recorded {
		if mask == 0 || entry.Type&mask != 0 {
			out = append(out, entry)
		}
	}
	return out
}
