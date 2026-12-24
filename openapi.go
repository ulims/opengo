package opengo

import (
	"encoding/json"
	"mime/multipart"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OpenAPIConfig configures the generated OpenAPI 3.1 document.
type OpenAPIConfig struct {
	Title       string // default Config.Name
	Version     string // default Config.Version
	Description string
	Servers     []string
	// BearerAuth adds a "bearerAuth" (JWT) security scheme; routes opt in
	// with .Security("bearerAuth").
	BearerAuth bool
	// SecuritySchemes adds raw OpenAPI security scheme objects.
	SecuritySchemes map[string]any
	// Customize edits the document before it is served.
	Customize func(doc map[string]any)
}

// OpenAPI builds an OpenAPI 3.1 document from the registered routes. Typed
// handlers (opengo.Handle) contribute parameters, request bodies, response
// schemas and validation constraints; route metadata (.Summary, .Tags,
// .Security, .Deprecated, .Response) is included.
func (a *App) OpenAPI(cfg OpenAPIConfig) map[string]any {
	if cfg.Title == "" {
		cfg.Title = a.config.Name
		if cfg.Title == "" {
			cfg.Title = "API"
		}
	}
	if cfg.Version == "" {
		cfg.Version = a.config.Version
		if cfg.Version == "" {
			cfg.Version = "0.0.0"
		}
	}
	g := &schemaGen{components: map[string]any{}, names: map[reflect.Type]string{}}
	g.addEnvelopeComponents(a.fastEnvelope)

	paths := map[string]map[string]any{}
	usedOps := map[string]int{}
	a.mu.Lock()
	routes := slices.Clone(a.routes)
	a.mu.Unlock()
	for _, rt := range routes {
		if rt.hidden || rt.Method == methodAny || rt.Method == http.MethodHead || rt.Method == http.MethodOptions {
			continue
		}
		p, pathParams := openAPIPath(rt.Pattern)
		if a.config.RedirectTrailingSlash && p != "/" && strings.HasSuffix(rt.Pattern, "/") {
			p += "/"
		}
		op := g.operation(a, rt, pathParams)
		id := rt.operationID
		if id == "" {
			id = rt.name
		}
		if id == "" {
			id = operationName(rt.Method, rt.Pattern)
		}
		id = sanitizeID(id)
		if n := usedOps[id]; n > 0 {
			usedOps[id]++
			id += strconv.Itoa(n + 1)
		} else {
			usedOps[id] = 1
		}
		op["operationId"] = id
		if paths[p] == nil {
			paths[p] = map[string]any{}
		}
		method := strings.ToLower(rt.Method)
		if rt.Method == MethodQuery {
			method = "x-query"
		}
		paths[p][method] = op
	}

	info := map[string]any{"title": cfg.Title, "version": cfg.Version}
	if cfg.Description != "" {
		info["description"] = cfg.Description
	}
	components := map[string]any{"schemas": g.components}
	schemes := map[string]any{}
	if cfg.BearerAuth {
		schemes["bearerAuth"] = map[string]any{"type": "http", "scheme": "bearer", "bearerFormat": "JWT"}
	}
	for k, v := range cfg.SecuritySchemes {
		schemes[k] = v
	}
	if len(schemes) > 0 {
		components["securitySchemes"] = schemes
	}
	doc := map[string]any{
		"openapi":    "3.1.0",
		"info":       info,
		"paths":      paths,
		"components": components,
	}
	if len(cfg.Servers) > 0 {
		servers := make([]map[string]any, len(cfg.Servers))
		for i, s := range cfg.Servers {
			servers[i] = map[string]any{"url": s}
		}
		doc["servers"] = servers
	}
	if cfg.Customize != nil {
		cfg.Customize(doc)
	}
	return doc
}

// ServeOpenAPI serves the generated document as JSON at path. It is built
// once, on first request, after all routes are registered.
func (a *App) ServeOpenAPI(path string, cfg OpenAPIConfig) *Route {
	var (
		once sync.Once
		body []byte
		err  error
	)
	return a.GET(path, func(c *Context) error {
		once.Do(func() { body, err = json.MarshalIndent(a.OpenAPI(cfg), "", "  ") })
		if err != nil {
			return Internal("Failed to build OpenAPI document").WithInternal(err)
		}
		return c.Blob(http.StatusOK, "application/json; charset=utf-8", body)
	}).Hide()
}

// ---------------------------------------------------------------- paths & operations

var nonIdent = regexp.MustCompile(`[^A-Za-z0-9_.]+`)

func sanitizeID(s string) string { return nonIdent.ReplaceAllString(s, "_") }

func operationName(method, pattern string) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(method))
	segs, _ := splitPattern(pattern)
	for _, s := range segs {
		word := s.value
		if s.kind != segStatic {
			word = "by_" + word
		}
		for part := range strings.FieldsFuncSeq(word, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') }) {
			b.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return b.String()
}

type pathParam struct {
	name, expr string
}

// openAPIPath converts "/orders/{id:[0-9]+}/files/*" to "/orders/{id}/files/{path}".
func openAPIPath(pattern string) (string, []pathParam) {
	segs, _ := splitPattern(pattern)
	if len(segs) == 0 {
		return "/", nil
	}
	var b strings.Builder
	var params []pathParam
	for _, s := range segs {
		b.WriteByte('/')
		switch s.kind {
		case segStatic:
			b.WriteString(s.value)
		case segParam:
			b.WriteString(s.prefix)
			b.WriteString("{" + s.value + "}")
			params = append(params, pathParam{name: s.value, expr: s.expr})
		case segWildcard:
			name := s.value
			if name == "*" {
				name = "path"
			}
			b.WriteString("{" + name + "}")
			params = append(params, pathParam{name: name})
		}
	}
	return b.String(), params
}

func (g *schemaGen) operation(a *App, rt *Route, pathParams []pathParam) map[string]any {
	op := map[string]any{}
	if rt.summary != "" {
		op["summary"] = rt.summary
	}
	if rt.description != "" {
		op["description"] = rt.description
	}
	if len(rt.tags) > 0 {
		op["tags"] = rt.tags
	}
	if rt.deprecated {
		op["deprecated"] = true
	}
	if len(rt.security) > 0 {
		sec := make([]map[string][]string, len(rt.security))
		for i, s := range rt.security {
			sec[i] = map[string][]string{s: {}}
		}
		op["security"] = sec
	}

	params := map[string]map[string]any{} // "in:name" -> param
	var order []string
	add := func(in, name string, schema map[string]any, required bool, desc string) {
		key := in + ":" + name
		if _, ok := params[key]; !ok {
			order = append(order, key)
		}
		p := map[string]any{"name": name, "in": in, "schema": schema}
		if required || in == "path" {
			p["required"] = true
		}
		if desc != "" {
			p["description"] = desc
		}
		params[key] = p
	}
	for _, pp := range pathParams {
		s := map[string]any{"type": "string"}
		if pp.expr != "" {
			s["pattern"] = "^(?:" + pp.expr + ")$"
		}
		add("path", pp.name, s, true, "")
	}

	responses := map[string]any{}
	info := rt.typed
	status := defaultStatus(rt.Method, 0)
	var bodyFields []reflect.StructField
	formFields, hasFiles := []reflect.StructField(nil), false
	if info != nil {
		status = defaultStatus(rt.Method, info.status)
		in := deref(info.in)
		if in.Kind() == reflect.Struct {
			for _, f := range flatFields(in) {
				rules := f.Tag.Get("validate")
				required := hasRule(rules, "required")
				desc := f.Tag.Get("doc")
				switch {
				case tagName(f, "param") != "" || tagName(f, "uri") != "":
					source := "param"
					if tagName(f, source) == "" {
						source = "uri"
					}
					name := tagName(f, source)
					s := g.bindingSchema(f, source)
					if prev, ok := params["path:"+name]; ok {
						if pat, ok := prev["schema"].(map[string]any)["pattern"]; ok {
							s["pattern"] = pat
						}
					}
					add("path", name, s, true, desc)
				case tagName(f, "query") != "":
					s := g.bindingSchema(f, "query")
					_, hasDefault := s["default"]
					add("query", tagName(f, "query"), s, required && !hasDefault, desc)
				case tagName(f, "header") != "":
					s := g.bindingSchema(f, "header")
					_, hasDefault := s["default"]
					add("header", tagName(f, "header"), s, required && !hasDefault, desc)
				case tagName(f, "form") != "":
					formFields = append(formFields, f)
					if f.Type == fileHeaderPtr || f.Type == fileHeaderSlice {
						hasFiles = true
					}
				default:
					if name, _ := jsonName(f); name != "" {
						bodyFields = append(bodyFields, f)
					}
				}
			}
		}
		if in.Kind() == reflect.Slice || in.Kind() == reflect.Array {
			op["requestBody"] = map[string]any{
				"required": true,
				"content":  map[string]any{"application/json": map[string]any{"schema": g.schema(in)}},
			}
			responses["400"] = errorResponse("Validation failed")
		}
		if len(bodyFields) > 0 || len(formFields) > 0 {
			content := map[string]any{}
			if len(bodyFields) > 0 {
				content["application/json"] = map[string]any{"schema": g.objectFromFields(bodyFields, "json")}
			}
			if len(formFields) > 0 {
				ct := "application/x-www-form-urlencoded"
				if hasFiles {
					ct = "multipart/form-data"
				}
				content[ct] = map[string]any{"schema": g.objectFromFields(formFields, "form")}
			}
			op["requestBody"] = map[string]any{"required": true, "content": content}
		}
		if in.Kind() == reflect.Struct && in.NumField() > 0 {
			responses["400"] = errorResponse("Validation failed")
		}
	}
	for _, key := range order {
		if op["parameters"] == nil {
			op["parameters"] = []any{}
		}
		op["parameters"] = append(op["parameters"].([]any), params[key])
	}

	code := strconv.Itoa(status)
	if status == http.StatusNoContent {
		responses[code] = map[string]any{"description": "No Content"}
	} else {
		var out reflect.Type
		if info != nil {
			out = info.out
		}
		responses[code] = map[string]any{
			"description": http.StatusText(status),
			"content":     map[string]any{"application/json": map[string]any{"schema": g.successSchema(out, a.fastEnvelope)}},
		}
	}
	if len(rt.security) > 0 {
		responses["401"] = errorResponse("Unauthorized")
		responses["403"] = errorResponse("Forbidden")
	}
	for st, rd := range rt.responses {
		r := map[string]any{"description": rd.description}
		if rd.body != nil {
			r["content"] = map[string]any{"application/json": map[string]any{"schema": g.schema(rd.body)}}
		} else if st >= 400 {
			r = errorResponse(rd.description)
		}
		responses[strconv.Itoa(st)] = r
	}
	responses["default"] = errorResponse("Error")
	op["responses"] = responses
	return op
}

func errorResponse(desc string) map[string]any {
	return map[string]any{
		"description": desc,
		"content": map[string]any{"application/json": map[string]any{
			"schema": map[string]any{"$ref": "#/components/schemas/ErrorResponse"},
		}},
	}
}

// ---------------------------------------------------------------- schemas

type schemaGen struct {
	components map[string]any
	names      map[reflect.Type]string
}

var (
	pageMetaType = reflect.TypeFor[PageMeta]()
	emptyType    = reflect.TypeFor[Empty]()
	rawJSONType  = reflect.TypeFor[json.RawMessage]()
	marshalerT   = reflect.TypeFor[json.Marshaler]()
	responderT   = reflect.TypeFor[Responder]()
)

func (g *schemaGen) addEnvelopeComponents(enterprise bool) {
	g.components["FieldError"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"field":   map[string]any{"type": "string"},
			"code":    map[string]any{"type": "string"},
			"message": map[string]any{"type": "string"},
		},
		"required": []string{"field", "message"},
	}
	if !enterprise {
		g.components["ErrorResponse"] = map[string]any{
			"type": "object",
			"properties": map[string]any{"error": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code":      map[string]any{"type": "string"},
					"message":   map[string]any{"type": "string"},
					"fields":    map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/FieldError"}},
					"requestId": map[string]any{"type": "string"},
				},
			}},
		}
		return
	}
	str := map[string]any{"type": "string"}
	common := map[string]any{
		"success":        map[string]any{"type": "boolean"},
		"statusCode":     map[string]any{"type": "integer"},
		"message":        str,
		"path":           str,
		"method":         str,
		"timestamp":      map[string]any{"type": "string", "format": "date-time"},
		"version":        str,
		"requestId":      str,
		"correlationId":  str,
		"traceId":        str,
		"environment":    str,
		"instanceId":     str,
		"idempotencyKey": str,
		"responseTime":   str,
	}
	errProps := map[string]any{
		"errorCode": map[string]any{"type": "string", "examples": []string{CodeValidationFailed, CodeNotFound}},
		"data":      map[string]any{"type": "null"},
		"meta":      map[string]any{"type": "null"},
		"error":     str,
		"errors":    map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/FieldError"}},
		"guidance":  map[string]any{},
	}
	for k, v := range common {
		errProps[k] = v
	}
	g.components["ErrorResponse"] = map[string]any{
		"type":       "object",
		"properties": errProps,
		"required":   []string{"success", "statusCode", "errorCode", "message", "error", "path", "method", "timestamp"},
	}
	g.components["SuccessEnvelope"] = map[string]any{
		"type":       "object",
		"properties": common,
		"required":   []string{"success", "statusCode", "message", "data", "path", "method", "timestamp"},
	}
	g.components["PageMeta"] = g.structSchema(pageMetaType)
}

// successSchema wraps out in the success envelope.
func (g *schemaGen) successSchema(out reflect.Type, enterprise bool) map[string]any {
	data := map[string]any{}
	var meta map[string]any
	switch {
	case out == nil:
		data = map[string]any{}
	case out == emptyType:
		data = map[string]any{"type": "null"}
	case out.Implements(responderT) && isPageType(out):
		items := out.Field(0).Type // Items []T
		data = g.schema(items)
		meta = map[string]any{
			"type":       "object",
			"properties": map[string]any{"pagination": map[string]any{"$ref": "#/components/schemas/PageMeta"}},
		}
	default:
		data = g.schema(out)
	}
	props := map[string]any{"data": data}
	if meta != nil {
		props["meta"] = meta
	}
	if !enterprise {
		return map[string]any{"type": "object", "properties": props}
	}
	return map[string]any{"allOf": []any{
		map[string]any{"$ref": "#/components/schemas/SuccessEnvelope"},
		map[string]any{"type": "object", "properties": props},
	}}
}

func isPageType(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == pageMetaType.PkgPath() && strings.HasPrefix(t.Name(), "Page[")
}

func deref(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func (g *schemaGen) schema(t reflect.Type) map[string]any {
	t = deref(t)
	switch t {
	case timeType:
		return map[string]any{"type": "string", "format": "date-time"}
	case durationType:
		return map[string]any{"type": "integer", "format": "int64", "description": "nanoseconds"}
	case rawJSONType:
		return map[string]any{}
	case emptyType:
		return map[string]any{"type": "null"}
	case reflect.TypeFor[multipart.FileHeader]():
		return map[string]any{"type": "string", "format": "binary"}
	}
	if t.Kind() != reflect.Struct && t.Implements(marshalerT) {
		return map[string]any{}
	}
	if t.Kind() != reflect.Struct && reflect.PointerTo(t).Implements(textUnmarshalerType) && t.Kind() != reflect.String {
		return map[string]any{"type": "string"}
	}
	switch t.Kind() {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int8, reflect.Int16, reflect.Int32:
		return map[string]any{"type": "integer", "format": "int32"}
	case reflect.Int, reflect.Int64:
		return map[string]any{"type": "integer", "format": "int64"}
	case reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint, reflect.Uint64:
		return map[string]any{"type": "integer", "minimum": 0}
	case reflect.Float32:
		return map[string]any{"type": "number", "format": "float"}
	case reflect.Float64:
		return map[string]any{"type": "number", "format": "double"}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "format": "byte"}
		}
		return map[string]any{"type": "array", "items": g.schema(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": g.schema(t.Elem())}
	case reflect.Interface:
		return map[string]any{}
	case reflect.Struct:
		if t.Name() == "" {
			return g.structSchema(t)
		}
		name, ok := g.names[t]
		if !ok {
			name = g.componentName(t)
			g.names[t] = name
			g.components[name] = map[string]any{} // recursion guard
			g.components[name] = g.structSchema(t)
		}
		return map[string]any{"$ref": "#/components/schemas/" + name}
	}
	return map[string]any{}
}

func (g *schemaGen) componentName(t reflect.Type) string {
	name := t.Name()
	if i := strings.IndexByte(name, '['); i >= 0 { // generics: Page[pkg.Product] -> Page_Product
		inner := name[i+1 : len(name)-1]
		if j := strings.LastIndexByte(inner, '.'); j >= 0 {
			inner = inner[j+1:]
		}
		name = name[:i] + "_" + inner
	}
	name = nonIdent.ReplaceAllString(name, "_")
	base, n := name, 1
	for {
		if _, taken := g.components[name]; !taken {
			return name
		}
		n++
		name = base + strconv.Itoa(n)
	}
}

func (g *schemaGen) structSchema(t reflect.Type) map[string]any {
	var fields []reflect.StructField
	for _, f := range flatFields(t) {
		if name, _ := jsonName(f); name != "" {
			fields = append(fields, f)
		}
	}
	return g.objectFromFields(fields, "json")
}

func (g *schemaGen) objectFromFields(fields []reflect.StructField, tag string) map[string]any {
	props := map[string]any{}
	var required []string
	for _, f := range fields {
		var name string
		var s map[string]any
		rules := f.Tag.Get("validate")
		if tag == "json" {
			name, _ = jsonName(f)
			s = g.schema(f.Type)
			if _, isRef := s["$ref"]; isRef && (f.Tag.Get("doc") != "" || rules != "") {
				s = map[string]any{"allOf": []any{s}}
			}
			applyRules(s, f.Type, rules)
		} else {
			name = tagName(f, tag)
			s = g.bindingSchema(f, tag)
		}
		if d := f.Tag.Get("doc"); d != "" {
			s["description"] = d
		}
		if ex := f.Tag.Get("example"); ex != "" {
			s["examples"] = []any{exampleValue(ex, deref(f.Type))}
		}
		props[name] = s
		if _, hasDefault := s["default"]; !hasDefault && hasRule(rules, "required") {
			required = append(required, name)
		}
	}
	out := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func exampleValue(raw string, t reflect.Type) any {
	switch t.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return v
		}
	case reflect.Float32, reflect.Float64:
		if v, err := strconv.ParseFloat(raw, 64); err == nil {
			return v
		}
	case reflect.Bool:
		if v, err := strconv.ParseBool(raw); err == nil {
			return v
		}
	}
	return raw
}

// flatFields returns exported fields, flattening embedded structs the way
// encoding/json does.
func flatFields(t reflect.Type) []reflect.StructField {
	var out []reflect.StructField
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			ft := deref(f.Type)
			if ft.Kind() == reflect.Struct && f.Tag.Get("json") == "" && !hasBindTag(f) {
				out = append(out, flatFields(ft)...)
				continue
			}
		}
		if f.IsExported() {
			out = append(out, f)
		}
	}
	return out
}

func jsonName(f reflect.StructField) (string, bool) {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "", false
	}
	name, opts, _ := strings.Cut(tag, ",")
	if hasBindTag(f) && tag == "" {
		return "", false // bound from param/query/header/form only
	}
	if name == "" {
		name = f.Name
	}
	return name, strings.Contains(opts, "omitempty")
}

func tagName(f reflect.StructField, tag string) string {
	name, _ := bindingTag(f, tag)
	return name
}

func (g *schemaGen) bindingSchema(f reflect.StructField, tag string) map[string]any {
	_, opts := bindingTag(f, tag)
	t := deref(f.Type)
	if usesParameterParser(t, opts) {
		s := map[string]any{"type": "string"}
		if opts.hasDefault && (opts.defaultValue != "" || !hasRule(f.Tag.Get("validate"), "required")) {
			s["default"] = opts.defaultValue
		}
		return s
	}
	s := g.schema(t)
	applyRules(s, t, f.Tag.Get("validate"))
	if t.Kind() == reflect.Array && (opts.collection != "" || !reflect.PointerTo(t).Implements(textUnmarshalerType)) {
		s["type"], s["items"] = "array", g.schema(t.Elem())
		delete(s, "format")
		s["minItems"], s["maxItems"] = t.Len(), t.Len()
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 && opts.collection != "" {
		s["type"], s["items"] = "array", g.schema(t.Elem())
		delete(s, "format")
	}
	if s["type"] == "array" && usesParameterParser(t.Elem(), opts) {
		s["items"] = map[string]any{"type": "string"}
		return s
	}
	if t == timeType && opts.timeLayout != "" && opts.timeLayout != time.RFC3339 {
		delete(s, "format")
		switch strings.ToLower(opts.timeLayout) {
		case "unix", "unixmilli", "unixmicro", "unixnano":
			s["type"], s["format"] = "integer", "int64"
		default:
			s["type"] = "string"
		}
	}
	if opts.hasDefault && t != timeType && s["type"] != nil && s["format"] != "byte" {
		value := reflect.New(f.Type).Elem()
		if err := setField(value, []string{opts.defaultValue}, opts, true); err == nil {
			if encoded, err := json.Marshal(value.Interface()); err == nil && string(encoded) != "null" &&
				(!hasRule(f.Tag.Get("validate"), "required") || !isBlank(value)) {
				s["default"] = json.RawMessage(encoded)
			}
		}
	}
	return s
}

func usesParameterParser(t reflect.Type, opts bindingOptions) bool {
	p := reflect.PointerTo(deref(t))
	return p.Implements(bindUnmarshalerType) ||
		opts.parser == textParameterParser && p.Implements(textUnmarshalerType)
}

func hasRule(rules, name string) bool {
	for r := range strings.SplitSeq(rules, ",") {
		if n, _, _ := strings.Cut(strings.TrimSpace(r), "="); n == name {
			return true
		}
	}
	return false
}

// applyRules maps validate tags onto JSON Schema keywords.
func applyRules(s map[string]any, t reflect.Type, rules string) {
	if rules == "" {
		return
	}
	t = deref(t)
	for r := range strings.SplitSeq(rules, ",") {
		name, param, _ := strings.Cut(strings.TrimSpace(r), "=")
		if name == "dive" {
			break
		}
		n, _ := strconv.ParseFloat(param, 64)
		switch name {
		case "min", "max", "len":
			var keys []string
			switch t.Kind() {
			case reflect.String:
				keys = map[string][]string{"min": {"minLength"}, "max": {"maxLength"}, "len": {"minLength", "maxLength"}}[name]
			case reflect.Slice, reflect.Array:
				keys = map[string][]string{"min": {"minItems"}, "max": {"maxItems"}, "len": {"minItems", "maxItems"}}[name]
			case reflect.Map:
				keys = map[string][]string{"min": {"minProperties"}, "max": {"maxProperties"}, "len": {"minProperties", "maxProperties"}}[name]
			default:
				keys = map[string][]string{"min": {"minimum"}, "max": {"maximum"}, "len": {"const"}}[name]
			}
			for _, k := range keys {
				s[k] = n
			}
		case "oneof":
			var enum []any
			for _, v := range strings.Fields(param) {
				enum = append(enum, exampleValue(v, t))
			}
			s["enum"] = enum
		case "uuid":
			s["format"] = "uuid"
		case "email":
			s["format"] = "email"
		}
	}
}
