package opengo

import (
	"bytes"
	"encoding"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Bind fills dst (a non-nil pointer) from the request and validates it. For
// struct targets, it also binds tagged request fields:
//
//  1. the body, when present, chosen by Content-Type: JSON (strict — unknown
//     fields rejected), XML, YAML, plain text, or a format in Config.Codecs.
//     Form and multipart bodies use `form:"name"` tags and support
//     *multipart.FileHeader and []*multipart.FileHeader;
//  2. path params (`param:"id"`, or gin-style `uri:"id"`), query (`query:"page"`) and headers
//     (`header:"X-Tenant-Id"`) — applied after the body, so a body can never
//     override a path id;
//  3. validation (Config.Validator, then dst.Validate() if implemented).
//
// Every failure is a 400 VALIDATION_FAILED with field errors (413/415 for
// size and media type).
func (c *Context) Bind(dst any) error {
	if c.bodyErr != nil {
		return c.bodyErr
	}
	ct := c.ContentType()
	codec := c.app.codecs[ct]
	hasBody := c.hasBody()
	switch {
	case codec != nil:
		if err := c.decodeMedia(codec, dst); err != nil {
			return err
		}
	case hasBody:
		switch {
		case isJSONType(ct):
			if err := c.decodeJSON(dst, false); err != nil {
				return err
			}
		case isXMLType(ct):
			if err := c.decodeXML(dst, false); err != nil {
				return err
			}
		case isYAMLType(ct) && c.app.config.YAML != nil:
			if err := c.decodeYAML(dst, false); err != nil {
				return err
			}
		case ct == MIMEText:
			if err := c.decodePlain(dst, false); err != nil {
				return err
			}
		case isFormType(ct):
			if err := c.parseForm(); err != nil {
				return err
			}
			if err := c.mapRequestForm(dst); err != nil {
				return err
			}
		default:
			return ErrUnsupportedMedia
		}
	case ct == "application/x-www-form-urlencoded":
		if err := c.mapRequestForm(dst); err != nil {
			return err
		}
	}
	if c.app.config.AdvancedFormMapping && !hasBody && codec == nil &&
		(c.req.Method == http.MethodGet || c.req.Method == http.MethodHead) {
		if err := bindTaggedSources(c, dst, srcParam); err != nil {
			return err
		}
		if err := c.mapQuery(dst); err != nil {
			return err
		}
		if err := bindTaggedSources(c, dst, srcHeader); err != nil {
			return err
		}
	} else if err := bindTaggedSources(c, dst, srcParam|srcQuery|srcHeader); err != nil {
		return err
	}
	return c.Validate(dst)
}

// Binder binds a request or selected request fields into dst. BindWith runs
// validation after binding succeeds.
type Binder interface {
	Bind(c *Context, dst any) error
}

// BinderFunc adapts a function to Binder. Use Context.Body to read request
// bodies with opengo's size limit and cache.
type BinderFunc func(c *Context, dst any) error

// Bind implements Binder.
func (f BinderFunc) Bind(c *Context, dst any) error { return f(c, dst) }

// BodyBinderFunc adapts a decoder of a required body to Binder. It receives
// size-limited, cached bytes, which it must treat as read-only. Use BinderFunc
// when selecting a decoder based on request headers or other request metadata.
type BodyBinderFunc func(body []byte, dst any) error

// Bind implements Binder.
func (f BodyBinderFunc) Bind(c *Context, dst any) error {
	body, err := c.bodyFor(true)
	if err != nil {
		return err
	}
	return f(body, dst)
}

// BindWith uses an explicitly selected binder and validates its output.
// Return *Error or an error with FieldErrors from the binder to control
// client error details. Other binder errors become a generic 400 response.
func (c *Context) BindWith(dst any, binder Binder) error {
	value := reflect.ValueOf(dst)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return Internal("Bind target must be a non-nil pointer")
	}
	if binder == nil {
		return Internal("BindWith requires a binder")
	}
	if err := binder.Bind(c, dst); err != nil {
		var e *Error
		var fields interface{ FieldErrors() []FieldError }
		if errors.As(err, &e) {
			return e
		}
		if errors.As(err, &fields) {
			return ValidationFields("Invalid request body", fields.FieldErrors()...)
		}
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return ErrPayloadTooLarge
		}
		return Validation("Invalid request body").WithInternal(err)
	}
	return c.Validate(dst)
}

// BindBody decodes a required JSON body into dst and validates it. Call
// Context.Body before binding if the same body needs to be bound more than once.
func (c *Context) BindBody(dst any) error {
	if err := c.decodeJSON(dst, true); err != nil {
		return err
	}
	return c.Validate(dst)
}

// BindXML decodes a required XML body into dst and validates it.
func (c *Context) BindXML(dst any) error {
	if err := c.decodeXML(dst, true); err != nil {
		return err
	}
	return c.Validate(dst)
}

// BindYAML decodes a required YAML body (Config.YAML) into dst and validates it.
func (c *Context) BindYAML(dst any) error {
	if err := c.decodeYAML(dst, true); err != nil {
		return err
	}
	return c.Validate(dst)
}

// BindPlain binds a required text/plain body to a string or byte slice and
// validates the result. A missing Content-Type is also accepted for this
// explicit binder. The byte slice is a copy of the cached body.
func (c *Context) BindPlain(dst any) error {
	if err := c.decodePlain(dst, true); err != nil {
		return err
	}
	return c.Validate(dst)
}

func (c *Context) decodePlain(dst any, required bool) error {
	if ct := c.ContentType(); ct != "" && ct != MIMEText {
		return ErrUnsupportedMedia
	}
	value := reflect.ValueOf(dst)
	if value.Kind() != reflect.Pointer || value.IsNil() {
		return Internal("Bind target must be a non-nil pointer")
	}
	value = value.Elem()
	asString := value.Kind() == reflect.String
	asBytes := value.Kind() == reflect.Slice && value.Type().Elem().Kind() == reflect.Uint8
	if !asString && !asBytes {
		if !required {
			return ErrUnsupportedMedia
		}
		return Internal("Plain text bind target must be a string or byte slice")
	}
	body, err := c.bodyFor(required)
	if err != nil || len(body) == 0 {
		return err
	}
	if asString {
		value.SetString(string(body))
	} else {
		value.SetBytes(bytes.Clone(body))
	}
	return nil
}

// BindURI fills only path-param fields (`param:"id"` or `uri:"id"`) and validates.
func (c *Context) BindURI(dst any) error {
	if err := bindTaggedSources(c, dst, srcParam); err != nil {
		return err
	}
	return c.Validate(dst)
}

// BindQuery binds query parameters and validates. By default it uses `query`
// tags. Config.AdvancedFormMapping also recognizes `form` tags and implicit
// field names.
func (c *Context) BindQuery(dst any) error {
	if err := c.mapQuery(dst); err != nil {
		return err
	}
	return c.Validate(dst)
}

// BindHeader fills only `header`-tagged fields and validates.
func (c *Context) BindHeader(dst any) error {
	if err := bindTaggedSources(c, dst, srcHeader); err != nil {
		return err
	}
	return c.Validate(dst)
}

// Validate runs the configured validator and the Validate() hook on v.
func (c *Context) Validate(v any) error {
	if c.app.config.Validator != nil {
		if err := c.app.config.Validator.Validate(v); err != nil {
			return asValidationError(err)
		}
	}
	if sv, ok := v.(interface{ Validate() error }); ok {
		if err := sv.Validate(); err != nil {
			return asValidationError(err)
		}
	}
	return nil
}

func asValidationError(err error) error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if fe, ok := err.(interface{ FieldErrors() []FieldError }); ok {
		return ValidationFields("Validation failed", fe.FieldErrors()...)
	}
	return Validation(err.Error())
}

func isJSONType(ct string) bool {
	return ct == "" || ct == "application/json" || strings.HasSuffix(ct, "+json")
}

func hasBody(r *http.Request) bool {
	return r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0
}

func (c *Context) hasBody() bool {
	if c.bodyRead {
		return len(c.body) > 0
	}
	return hasBody(c.req)
}

// Body reads and caches the raw request body (bounded by Config.BodyLimit).
// Later Bind / BindBody calls decode from the cache.
func (c *Context) Body() ([]byte, error) {
	if c.bodyRead {
		return c.body, c.bodyErr
	}
	c.bodyRead = true
	if !hasBody(c.req) {
		return nil, nil
	}
	limit := c.maxBody()
	if limit > 0 && c.req.ContentLength > limit {
		c.bodyErr = ErrPayloadTooLarge
		return nil, c.bodyErr
	}
	b, err := io.ReadAll(c.limitReader(c.req.Body, limit))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			c.bodyErr = ErrPayloadTooLarge
		} else {
			c.bodyErr = Validation("Failed to read request body").WithInternal(err)
		}
		return nil, c.bodyErr
	}
	c.body = b
	return b, nil
}

func (c *Context) decodeJSON(dst any, required bool) error {
	if c.bodyErr != nil {
		return c.bodyErr
	}
	if !c.hasBody() {
		if required {
			return ErrBodyRequired
		}
		return nil
	}
	if !isJSONType(c.ContentType()) {
		return ErrUnsupportedMedia
	}
	var src io.Reader
	if c.bodyRead {
		src = bytes.NewReader(c.body)
	} else {
		limit := c.maxBody()
		if limit > 0 && c.req.ContentLength > limit {
			return ErrPayloadTooLarge
		}
		src = c.limitReader(c.req.Body, limit)
	}
	dec := c.app.json.NewDecoder(src)
	if c.app.config.JSONUseNumber {
		numbers, ok := dec.(interface{ UseNumber() })
		if !ok {
			return Internal("Configured JSON decoder does not support UseNumber")
		}
		numbers.UseNumber()
	}
	if !c.app.config.AllowUnknownFields {
		dec.DisallowUnknownFields()
	}
	err := dec.Decode(dst)
	if c.bodyOverLimit() {
		return ErrPayloadTooLarge
	}
	if err != nil {
		return jsonError(err, required)
	}
	// Reject trailing data: `{"a":1}{"b":2}` is not a valid body.
	more := dec.More()
	if c.bodyOverLimit() {
		return ErrPayloadTooLarge
	}
	if more {
		return Validation("Request body must contain a single JSON object")
	}
	return nil
}

func jsonError(err error, required bool) error {
	var mbe *http.MaxBytesError
	text := err.Error()
	switch {
	case errors.Is(err, io.EOF):
		if required {
			return ErrBodyRequired
		}
		return nil
	case errors.As(err, &mbe):
		return ErrPayloadTooLarge
	}
	if field, typ, ok := unmarshalTypeError(err); ok {
		if field == "" {
			field = "body"
		}
		return ValidationFields("Invalid request body", FieldError{
			Field: field, Code: "invalid_type", Message: field + " must be of type " + typ,
		})
	}
	if isSyntaxError(err) || errors.Is(err, io.ErrUnexpectedEOF) {
		return Validation("Malformed JSON request body")
	}
	if i := strings.Index(text, "unknown field "); i >= 0 {
		field := strings.Trim(text[i+len("unknown field "):], `"`)
		return ValidationFields("Invalid request body", FieldError{
			Field: field, Code: "unknown_field", Message: field + " is not allowed",
		})
	}
	if strings.Contains(text, "json: Unmarshal(non-pointer") || strings.Contains(text, "json: Unmarshal(nil") {
		return Internal("Invalid bind target").WithInternal(err)
	}
	return Validation("Invalid request body").WithInternal(err)
}

func unmarshalTypeError(err error) (field, typ string, ok bool) {
	var ute *json.UnmarshalTypeError
	if errors.As(err, &ute) {
		return ute.Field, ute.Type.String(), true
	}
	return "", "", false
}

func isSyntaxError(err error) bool {
	var se *json.SyntaxError
	return errors.As(err, &se)
}

// ---------------------------------------------------------------- XML / YAML

func (c *Context) bodyFor(required bool) ([]byte, error) {
	if c.bodyErr != nil {
		return nil, c.bodyErr
	}
	if !c.hasBody() {
		if required {
			return nil, ErrBodyRequired
		}
		return nil, nil
	}
	b, err := c.Body()
	if err != nil {
		return nil, err
	}
	if len(b) == 0 && required {
		return nil, ErrBodyRequired
	}
	return b, nil
}

func (c *Context) decodeXML(dst any, required bool) error {
	if c.hasBody() && !isXMLType(c.ContentType()) {
		return ErrUnsupportedMedia
	}
	b, err := c.bodyFor(required)
	if err != nil || len(b) == 0 {
		return err
	}
	if err := xml.Unmarshal(b, dst); err != nil {
		var se *xml.SyntaxError
		if errors.As(err, &se) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return Validation("Malformed XML request body")
		}
		return Validation("Invalid request body").WithInternal(err)
	}
	return nil
}

func (c *Context) decodeYAML(dst any, required bool) error {
	codec := c.app.config.YAML
	if codec == nil {
		return ErrYAMLNotConfigured
	}
	if c.hasBody() && !isYAMLType(c.ContentType()) {
		return ErrUnsupportedMedia
	}
	b, err := c.bodyFor(required)
	if err != nil || len(b) == 0 {
		return err
	}
	if err := codec.Unmarshal(b, dst); err != nil {
		return Validation("Malformed YAML request body").WithInternal(err)
	}
	return nil
}

// ---------------------------------------------------------------- forms

func (c *Context) parseForm() error {
	if c.bodyErr != nil {
		return c.bodyErr
	}
	if c.formErr != nil {
		return c.formErr
	}
	r := c.req
	multipart := c.ContentType() == "multipart/form-data"
	if multipart && r.MultipartForm != nil || !multipart && r.PostForm != nil {
		return nil
	}
	if r.Body != nil {
		if c.bodyRead {
			r.Body = io.NopCloser(bytes.NewReader(c.body))
		} else if limit := c.maxBody(); limit > 0 {
			if r.ContentLength > limit {
				c.formErr = ErrPayloadTooLarge
				return c.formErr
			}
			r.Body = c.limitReader(r.Body, limit)
		}
	}
	var err error
	if multipart {
		err = r.ParseMultipartForm(c.app.config.MaxMultipartMemory)
		c.ownMultipart(r.MultipartForm)
	} else {
		err = r.ParseForm()
	}
	if c.bodyOverLimit() {
		c.formErr = ErrPayloadTooLarge
	} else if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			c.formErr = ErrPayloadTooLarge
		} else {
			c.formErr = Validation("Malformed form body").WithInternal(err)
		}
	}
	return c.formErr
}

// ---------------------------------------------------------------- tags

type source uint8

const (
	srcParam source = 1 << iota
	srcQuery
	srcHeader
	srcForm
)

type fieldBinding struct {
	index   []int
	src     source
	name    string
	options bindingOptions
	file    int // 0 = not a file, 1 = *FileHeader, 2 = []*FileHeader
}

type bindingOptions struct {
	defaultValue string
	hasDefault   bool
	collection   string
	timeLayout   string
	timeLocation string
	timeUTC      bool
	parser       string
	advanced     bool
}

func bindingTag(f reflect.StructField, tag string) (string, bindingOptions) {
	name, tail, _ := strings.Cut(f.Tag.Get(tag), ",")
	if name == "-" {
		return "", bindingOptions{}
	}
	opts := bindingOptions{
		collection:   f.Tag.Get("collection_format"),
		timeLayout:   f.Tag.Get("time_format"),
		timeLocation: f.Tag.Get("time_location"),
	}
	opts.timeUTC, _ = strconv.ParseBool(f.Tag.Get("time_utc"))
	for option := range strings.SplitSeq(tail, ",") {
		key, value, ok := strings.Cut(option, "=")
		if !ok {
			continue
		}
		switch key {
		case "default":
			opts.defaultValue, opts.hasDefault = value, true
		case "parser":
			opts.parser = value
		}
	}
	if name == "" && (opts.hasDefault || opts.parser != "") {
		name = f.Name
	}
	return name, opts
}

var bindCache sync.Map // reflect.Type -> []fieldBinding

var (
	fileHeaderPtr   = reflect.TypeFor[*multipart.FileHeader]()
	fileHeaderSlice = reflect.TypeFor[[]*multipart.FileHeader]()
)

func bindingsFor(t reflect.Type) []fieldBinding {
	if v, ok := bindCache.Load(t); ok {
		return v.([]fieldBinding)
	}
	var out []fieldBinding
	collectBindings(t, nil, &out)
	bindCache.Store(t, out)
	return out
}

var tagSources = [...]struct {
	tag string
	src source
}{{"param", srcParam}, {"uri", srcParam}, {"query", srcQuery}, {"header", srcHeader}, {"form", srcForm}}

func hasBindTag(f reflect.StructField) bool {
	for _, s := range tagSources {
		if f.Tag.Get(s.tag) != "" {
			return true
		}
	}
	return false
}

func collectBindings(t reflect.Type, prefix []int, out *[]fieldBinding) {
	for i := range t.NumField() {
		f := t.Field(i)
		idx := append(append([]int(nil), prefix...), i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct && !hasBindTag(f) {
			collectBindings(f.Type, idx, out)
			continue
		}
		if !f.IsExported() {
			continue
		}
		for _, s := range tagSources {
			name, opts := bindingTag(f, s.tag)
			if name == "" {
				continue
			}
			fb := fieldBinding{index: idx, src: s.src, name: name, options: opts}
			switch f.Type {
			case fileHeaderPtr:
				fb.file = 1
			case fileHeaderSlice:
				fb.file = 2
			}
			*out = append(*out, fb)
		}
	}
}

func bindTaggedSources(c *Context, dst any, which source) error {
	rv := reflect.ValueOf(dst)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return Internal("Bind target must be a non-nil pointer")
	}
	rv = rv.Elem()
	if rv.Kind() != reflect.Struct {
		return nil
	}
	bindings := bindingsFor(rv.Type())
	if len(bindings) == 0 {
		return nil
	}
	var fields []FieldError
	for _, b := range bindings {
		if b.src&which == 0 {
			continue
		}
		var values []string
		switch b.src {
		case srcParam:
			if v := c.Param(b.name); v != "" {
				values = []string{v}
			}
		case srcQuery:
			if c.req.URL.RawQuery != "" {
				values = c.QueryValues()[b.name]
			}
		case srcHeader:
			values = c.req.Header.Values(b.name)
		case srcForm:
			if b.file != 0 {
				if mf := c.req.MultipartForm; mf != nil && len(mf.File[b.name]) > 0 {
					files := mf.File[b.name]
					f := rv.FieldByIndex(b.index)
					if b.file == 1 {
						f.Set(reflect.ValueOf(files[0]))
					} else {
						f.Set(reflect.ValueOf(files))
					}
				}
				continue
			}
			values = c.req.PostForm[b.name]
		}
		f := rv.FieldByIndex(b.index)
		fromDefault := len(values) == 0
		if fromDefault && (!b.options.hasDefault || !f.IsZero()) {
			continue
		}
		if fromDefault {
			values = []string{b.options.defaultValue}
		}
		if err := setField(f, values, b.options, fromDefault); err != nil {
			fields = append(fields, bindingFieldError(b.name, err))
		}
	}
	if len(fields) > 0 {
		return ValidationFields("Invalid request parameters", fields...)
	}
	return nil
}

func bindingFieldError(name string, err error) FieldError {
	return FieldError{Field: name, Code: "invalid_type", Message: name + " " + err.Error()}
}

// BindUnmarshaler decodes an individual parameter. It also works on a
// collection type that consumes its first value as a whole.
type BindUnmarshaler interface {
	UnmarshalParam(param string) error
}

const textParameterParser = "encoding.TextUnmarshaler"

var (
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	bindUnmarshalerType = reflect.TypeFor[BindUnmarshaler]()
	durationType        = reflect.TypeFor[time.Duration]()
	timeType            = reflect.TypeFor[time.Time]()
)

func setField(f reflect.Value, values []string, opts bindingOptions, fromDefault bool) error {
	if f.Kind() == reflect.Pointer {
		if opts.collection == "" && !opts.advanced && f.Type().Implements(textUnmarshalerType) {
			return setScalar(f, values[0], opts)
		}
		v := reflect.New(f.Type().Elem())
		if err := setField(v.Elem(), values, opts, fromDefault); err != nil {
			return err
		}
		f.Set(v)
		return nil
	}
	switch f.Kind() {
	case reflect.Array, reflect.Slice:
	default:
		return setScalar(f, values[0], opts)
	}
	byteSlice := f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.Uint8
	useText := opts.collection == "" && (f.Kind() == reflect.Array || byteSlice)
	if handled, err := unmarshalParameter(f, values[0], opts, useText); handled {
		return err
	}
	if byteSlice && opts.collection == "" && !opts.advanced {
		return fmt.Errorf("has unsupported type %s", f.Type())
	}

	parts, err := collectionValues(values, opts.collection, fromDefault)
	if err != nil {
		return err
	}
	var result reflect.Value
	if f.Kind() == reflect.Array {
		if len(parts) != f.Len() {
			return fmt.Errorf("must contain exactly %d values", f.Len())
		}
		result = reflect.New(f.Type()).Elem()
	} else {
		result = reflect.MakeSlice(f.Type(), len(parts), len(parts))
	}
	for i, part := range parts {
		if err := setScalar(result.Index(i), part, opts); err != nil {
			return err
		}
	}
	f.Set(result)
	return nil
}

func collectionValues(values []string, format string, fromDefault bool) ([]string, error) {
	var separator string
	switch format {
	case "", "csv":
		separator = ","
	case "multi":
		separator = ""
	case "ssv":
		separator = " "
	case "tsv":
		separator = "\t"
	case "pipes":
		separator = "|"
	default:
		return nil, fmt.Errorf("has unsupported collection format %q", format)
	}
	if fromDefault {
		separator = ";"
	}
	if separator == "" {
		return values, nil
	}
	var parts []string
	for _, value := range values {
		for part := range strings.SplitSeq(value, separator) {
			part = strings.TrimSpace(part)
			if part != "" || format != "" && !fromDefault {
				parts = append(parts, part)
			}
		}
	}
	return parts, nil
}

func setScalar(f reflect.Value, raw string, opts bindingOptions) error {
	if f.Kind() == reflect.Pointer {
		v := reflect.New(f.Type().Elem())
		if err := setScalar(v.Elem(), raw, opts); err != nil {
			return err
		}
		f.Set(v)
		return nil
	}
	if handled, err := unmarshalParameter(f, raw, opts, f.Type() != timeType); handled {
		return err
	}
	if f.Type() == timeType {
		t, err := opts.parseTime(raw)
		if err != nil {
			return err
		}
		f.Set(reflect.ValueOf(t))
		return nil
	}
	if f.Type() == durationType {
		d, err := time.ParseDuration(raw)
		if err != nil {
			return errors.New("must be a duration (e.g. 30s)")
		}
		f.SetInt(int64(d))
		return nil
	}
	raw = strings.TrimSpace(raw)
	switch f.Kind() {
	case reflect.String:
		f.SetString(raw)
	case reflect.Bool:
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return errors.New("must be a boolean")
		}
		f.SetBool(v)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v, err := strconv.ParseInt(raw, 10, f.Type().Bits())
		if err != nil {
			return errors.New("must be an integer")
		}
		f.SetInt(v)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v, err := strconv.ParseUint(raw, 10, f.Type().Bits())
		if err != nil {
			return errors.New("must be a non-negative integer")
		}
		f.SetUint(v)
	case reflect.Float32, reflect.Float64:
		v, err := strconv.ParseFloat(raw, f.Type().Bits())
		if err != nil {
			return errors.New("must be a number")
		}
		f.SetFloat(v)
	case reflect.Struct, reflect.Map:
		if opts.advanced {
			value := reflect.New(f.Type())
			if err := json.Unmarshal([]byte(raw), value.Interface()); err != nil {
				return errors.New("must contain a valid JSON value")
			}
			f.Set(value.Elem())
			return nil
		}
		return fmt.Errorf("has unsupported type %s", f.Type())
	default:
		return fmt.Errorf("has unsupported type %s", f.Type())
	}
	return nil
}

func unmarshalParameter(f reflect.Value, raw string, opts bindingOptions, implicitText bool) (bool, error) {
	if !f.CanAddr() {
		return false, nil
	}
	p := f.Addr()
	if !p.CanInterface() {
		return false, nil
	}
	useText := p.Type().Implements(textUnmarshalerType)
	textFirst := opts.parser == textParameterParser || implicitText && !opts.advanced
	if (!useText || !textFirst) && p.Type().Implements(bindUnmarshalerType) {
		if err := p.Interface().(BindUnmarshaler).UnmarshalParam(raw); err != nil {
			return true, errors.New("has an invalid value")
		}
		return true, nil
	}
	if useText && (textFirst || implicitText) {
		if err := p.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(raw)); err != nil {
			return true, errors.New("has an invalid value")
		}
		return true, nil
	}
	return false, nil
}

func (opts bindingOptions) parseTime(raw string) (time.Time, error) {
	if opts.timeLayout == "" && !opts.timeUTC && opts.timeLocation == "" {
		var t time.Time
		if err := t.UnmarshalText([]byte(raw)); err != nil {
			return time.Time{}, errors.New("has an invalid value")
		}
		return t, nil
	}
	format := strings.ToLower(opts.timeLayout)
	switch format {
	case "unix", "unixmilli", "unixmicro", "unixnano":
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return time.Time{}, errors.New("must be an integer Unix timestamp")
		}
		switch format {
		case "unix":
			return time.Unix(n, 0).UTC(), nil
		case "unixmilli":
			return time.UnixMilli(n).UTC(), nil
		case "unixmicro":
			return time.UnixMicro(n).UTC(), nil
		default:
			return time.Unix(0, n).UTC(), nil
		}
	}
	layout := opts.timeLayout
	if layout == "" {
		layout = time.RFC3339
	}
	location := time.Local
	if opts.timeUTC {
		location = time.UTC
	}
	if opts.timeLocation != "" {
		var err error
		location, err = time.LoadLocation(opts.timeLocation)
		if err != nil {
			return time.Time{}, fmt.Errorf("has unknown time location %q", opts.timeLocation)
		}
	}
	t, err := time.ParseInLocation(layout, raw, location)
	if err != nil {
		return time.Time{}, fmt.Errorf("must match time format %q", layout)
	}
	return t, nil
}
