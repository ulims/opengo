package opengo

import (
	"encoding/xml"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// MIME types understood by rendering, binding and content negotiation.
const (
	MIMEJSON = "application/json"
	MIMEXML  = "application/xml"
	MIMEXML2 = "text/xml"
	MIMEYAML = "application/yaml"
	MIMEHTML = "text/html"
	MIMEText = "text/plain"
)

var (
	hXML        = []string{"application/xml; charset=utf-8"}[:1:1]
	hYAML       = []string{"application/yaml; charset=utf-8"}[:1:1]
	hHTML       = []string{"text/html; charset=utf-8"}[:1:1]
	yamlAliases = [...]string{"application/x-yaml", "text/yaml", "text/x-yaml"}
)

// YAMLCodec plugs a YAML implementation into rendering and binding. opengo
// stays stdlib-only, so there is no default: pass e.g. a small adapter over
// gopkg.in/yaml.v3 or sigs.k8s.io/yaml in Config.YAML.
type YAMLCodec interface {
	Marshal(v any) ([]byte, error)
	Unmarshal(data []byte, v any) error
}

// ErrYAMLNotConfigured is returned by c.YAML and c.BindYAML when Config.YAML is nil.
var ErrYAMLNotConfigured = Internal("YAML codec not configured (set opengo.Config.YAML)")

// ---------------------------------------------------------------- XML / YAML

// XML writes v encoded with encoding/xml.
func (c *Context) XML(status int, v any) error {
	b := getBuf()
	defer putBuf(b)
	if err := xml.NewEncoder(b).Encode(v); err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	return c.writeBody(status, hXML, b.Bytes())
}

// YAML writes v encoded with Config.YAML.
func (c *Context) YAML(status int, v any) error {
	return c.writeYAML(status, hYAML, v)
}

func (c *Context) writeYAML(status int, contentType []string, v any) error {
	codec := c.app.config.YAML
	if codec == nil {
		return ErrYAMLNotConfigured
	}
	out, err := codec.Marshal(v)
	if err != nil {
		return Internal("Failed to encode response").WithInternal(err)
	}
	return c.writeBody(status, contentType, out)
}

func (c *Context) writeBody(status int, contentType []string, body []byte) error {
	h := c.res.Header()
	h["Content-Type"] = contentType
	h["X-Content-Type-Options"] = hNoSniff
	c.res.WriteHeader(status)
	if !c.canWriteBody(status) {
		return nil
	}
	_, err := c.res.Write(body)
	return err
}

func (c *Context) canWriteBody(status int) bool {
	return c.req.Method != http.MethodHead && status >= http.StatusOK &&
		status != http.StatusNoContent && status != http.StatusResetContent && status != http.StatusNotModified
}

// ResponseRenderer writes a single response body. Context.Render buffers
// the output so a render failure can be handled before writing the status.
type ResponseRenderer interface {
	Render(io.Writer) error
}

// ResponseRendererFunc adapts a function to ResponseRenderer.
type ResponseRendererFunc func(io.Writer) error

// Render implements ResponseRenderer.
func (f ResponseRendererFunc) Render(w io.Writer) error { return f(w) }

// Render uses a per-response renderer with the given content type.
func (c *Context) Render(status int, contentType string, renderer ResponseRenderer) error {
	if renderer == nil {
		return Internal("Render requires a response renderer")
	}
	b := getBuf()
	defer putBuf(b)
	if err := renderer.Render(b); err != nil {
		return Internal("Failed to render response").WithInternal(err)
	}
	return c.writeBody(status, []string{contentType}, b.Bytes())
}

// ---------------------------------------------------------------- HTML

// SetHTMLTemplate sets the templates used by c.HTML.
func (a *App) SetHTMLTemplate(t *template.Template) {
	a.html = t
	a.htmlReload = nil
}

// SetFuncMap sets template functions for LoadHTMLGlob / LoadHTMLFiles /
// LoadHTMLFS. Call it before loading.
func (a *App) SetFuncMap(fm template.FuncMap) { a.funcs = fm }

// SetHTMLDelims sets the template action delimiters. Call it before loading
// templates with LoadHTMLGlob, LoadHTMLFiles or LoadHTMLFS.
func (a *App) SetHTMLDelims(left, right string) {
	a.htmlLeft, a.htmlRight = left, right
}

// LoadHTMLGlob parses the templates matching pattern (panics on error, like gin).
func (a *App) LoadHTMLGlob(pattern string) {
	a.loadHTML(func() (*template.Template, error) {
		return a.newTemplate().ParseGlob(pattern)
	})
}

// LoadHTMLFiles parses the named template files (panics on error).
func (a *App) LoadHTMLFiles(files ...string) {
	files = slices.Clone(files)
	a.loadHTML(func() (*template.Template, error) {
		return a.newTemplate().ParseFiles(files...)
	})
}

// LoadHTMLFS parses templates from fsys, e.g. an embed.FS (panics on error).
func (a *App) LoadHTMLFS(fsys fs.FS, patterns ...string) {
	patterns = slices.Clone(patterns)
	a.loadHTML(func() (*template.Template, error) {
		return a.newTemplate().ParseFS(fsys, patterns...)
	})
}

func (a *App) loadHTML(parse func() (*template.Template, error)) {
	a.SetHTMLTemplate(template.Must(parse()))
	if a.config.ReloadHTML {
		a.htmlReload = parse
	}
}

func (a *App) newTemplate() *template.Template {
	t := template.New("").Delims(a.htmlLeft, a.htmlRight)
	if a.funcs != nil {
		t = t.Funcs(a.funcs)
	}
	return t
}

// HTML renders the named template with data (html/template, so output is
// contextually escaped). The page is rendered into a buffer first, so a
// template error becomes a clean 500 instead of a half-written page.
func (c *Context) HTML(status int, name string, data any) error {
	t := c.app.html
	if load := c.app.htmlReload; load != nil {
		var err error
		t, err = load()
		if err != nil {
			return Internal("Failed to load template").WithInternal(err)
		}
	}
	if t == nil {
		return Internal("HTML templates not loaded (use LoadHTMLGlob, LoadHTMLFS or SetHTMLTemplate)")
	}
	b := getBuf()
	defer putBuf(b)
	if err := t.ExecuteTemplate(b, name, data); err != nil {
		return Internal("Failed to render template").WithInternal(err)
	}
	return c.writeBody(status, hHTML, b.Bytes())
}

// ---------------------------------------------------------------- negotiation

// Negotiation describes what a handler can offer to c.Negotiate.
type Negotiation struct {
	// Offered lists the formats in server preference order. Default: JSON,
	// XML, then YAML when Config.YAML is set, HTML when HTMLName is set,
	// and any formats registered in Config.Codecs in alphabetical order.
	Offered []string
	// Data is rendered in whichever format is chosen…
	Data any
	// …unless a format-specific value is given.
	JSONData, XMLData, YAMLData any
	// CodecData overrides Data for individual media types in Config.Codecs.
	CodecData map[string]any
	// HTMLName / HTMLData render a template when text/html wins.
	HTMLName string
	HTMLData any
}

// ErrNotAcceptable is returned when no offered format matches Accept.
var ErrNotAcceptable = NewError(http.StatusNotAcceptable, CodeNotAcceptable, "None of the available response formats is acceptable")

// Negotiate renders n in the selected format. See NegotiateFormat for how the
// request's Accept header and SetAccepted affect selection. Nothing acceptable
// yields a 406.
func (c *Context) Negotiate(status int, n Negotiation) error {
	offered := n.Offered
	if len(offered) == 0 {
		offered = []string{MIMEJSON, MIMEXML}
		if c.app.config.YAML != nil {
			offered = append(offered, MIMEYAML)
		}
		if n.HTMLName != "" {
			offered = append(offered, MIMEHTML)
		}
		if c.app.config.YAML != nil {
			offered = append(offered, yamlAliases[:]...)
		}
		offered = append(offered, c.app.codecOffers...)
	}
	c.res.Header().Add("Vary", "Accept")
	pick := func(specific any) any {
		if specific != nil {
			return specific
		}
		return n.Data
	}
	format := strings.ToLower(c.NegotiateFormat(offered...))
	switch format {
	case MIMEJSON:
		return c.JSON(status, pick(n.JSONData))
	case MIMEXML, MIMEXML2:
		return c.XML(status, pick(n.XMLData))
	case MIMEYAML:
		return c.YAML(status, pick(n.YAMLData))
	case MIMEHTML:
		data := n.HTMLData
		if data == nil {
			data = n.Data
		}
		return c.HTML(status, n.HTMLName, data)
	case MIMEText:
		if s, ok := n.Data.(string); ok {
			return c.String(status, s)
		}
		return ErrNotAcceptable
	case "":
		return ErrNotAcceptable
	default:
		if c.app.codecs[format] != nil {
			return c.Encode(status, format, pick(n.CodecData[format]))
		}
		if isYAMLType(format) {
			return c.writeYAML(status, []string{format + "; charset=utf-8"}, pick(n.YAMLData))
		}
		return Internal("Negotiate: no renderer for offered format")
	}
}

// SetAccepted overrides the request's accepted media ranges for negotiation
// without changing its Accept header. Pass one media type or wildcard per
// argument in preference order. With no arguments, negotiation uses Accept
// again. The override is inherited when this request enters a mounted app.
func (c *Context) SetAccepted(formats ...string) {
	if len(formats) == 0 {
		c.accepted = nil
		return
	}
	c.accepted = slices.Clone(formats)
}

// NegotiateFormat returns the preferred offer, or "" when none is acceptable.
// An override from SetAccepted takes precedence and matches in the order set.
// For Accept header ties in quality, the more specific entry wins, then the
// earlier offer. A missing or empty Accept picks the first offer.
func (c *Context) NegotiateFormat(offered ...string) string {
	if len(offered) == 0 {
		return ""
	}
	if len(c.accepted) > 0 {
		for _, accepted := range c.accepted {
			for _, offer := range offered {
				if quality, _ := acceptQuality(accepted, offer); quality > 0 {
					return offer
				}
			}
		}
		return ""
	}
	headers := c.req.Header.Values("Accept")
	switch len(headers) {
	case 0:
		return offered[0]
	}
	accept := headers[0]
	if len(headers) > 1 {
		accept = strings.Join(headers, ",")
	}
	if strings.TrimSpace(accept) == "" {
		return offered[0]
	}
	best, bestQ, bestSpec := "", 0.0, -1
	for _, offer := range offered {
		q, spec := acceptQuality(accept, offer)
		if q > bestQ || (q == bestQ && q > 0 && spec > bestSpec) {
			best, bestQ, bestSpec = offer, q, spec
		}
	}
	return best
}

// acceptQuality returns the q-value the Accept header gives offer and how
// specific the matching entry was (2 exact, 1 type/*, 0 */*). The most
// specific matching entry decides, as RFC 9110 requires.
func acceptQuality(accept, offer string) (float64, int) {
	otype, osub, _ := strings.Cut(strings.ToLower(offer), "/")
	q, spec := 0.0, -1
	for part := range strings.SplitSeq(accept, ",") {
		mt, params, _ := strings.Cut(part, ";")
		atype, asub, _ := strings.Cut(strings.ToLower(strings.TrimSpace(mt)), "/")
		s := -1
		switch {
		case atype == otype && asub == osub:
			s = 2
		case atype == otype && asub == "*":
			s = 1
		case atype == "*" && asub == "*":
			s = 0
		}
		if s < spec || s < 0 {
			continue
		}
		pq := 1.0
		for p := range strings.SplitSeq(params, ";") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(p), "q="); ok {
				if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 1 {
					pq = f
				}
			}
		}
		if s > spec {
			q, spec = pq, s
		} else if pq > q {
			q = pq
		}
	}
	return q, spec
}

// isXMLType reports XML media types (application/xml, text/xml, +xml).
func isXMLType(ct string) bool {
	return ct == MIMEXML || ct == MIMEXML2 || strings.HasSuffix(ct, "+xml")
}

// isYAMLType reports YAML media types.
func isYAMLType(ct string) bool {
	return ct == MIMEYAML || slices.Contains(yamlAliases[:], ct)
}
