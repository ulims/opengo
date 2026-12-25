package i18n

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/ulims/opengo"
	"golang.org/x/text/language"
)

// Resolve selects a supported profile locale, then a weighted Accept-Language
// preference, then the configured default. Invalid preferences are ignored.
func (c *Catalog) Resolve(preferred, accept string) string {
	if preferred != "" {
		if tag, err := language.Parse(preferred); err == nil && tag != language.Und {
			if _, i, confidence := c.matcher.Match(tag); confidence >= language.High {
				return c.tags[i].String()
			}
		}
	}
	if tags, _, err := language.ParseAcceptLanguage(accept); err == nil {
		if _, i, confidence := c.matcher.Match(tags...); confidence >= language.High {
			return c.tags[i].String()
		}
	}
	return c.fallback[len(c.fallback)-1]
}

// WithLocale binds a locale to a worker or incoming RPC context.
func (c *Catalog) WithLocale(ctx context.Context, locale string) context.Context {
	return context.WithValue(ctx, requestKey{}, c.requests[c.Resolve(locale, "")])
}

// Middleware resolves language once. Register after authentication if Preferred
// reads a user profile. Profile-dependent responses are marked private.
func (c *Catalog) Middleware() opengo.Middleware {
	return func(next opengo.HandlerFunc) opengo.HandlerFunc {
		return func(ctx *opengo.Context) error {
			pref := ""
			if c.preferred != nil {
				pref = c.preferred(ctx)
			}
			name := c.Resolve(pref, strings.Join(ctx.Request().Header.Values("Accept-Language"), ","))
			ctx.SetContext(context.WithValue(ctx.Context(), requestKey{}, c.requests[name]))
			h := ctx.Response().Header()
			h.Add("Vary", "Accept-Language")
			h.Set("Content-Language", name)
			if pref != "" {
				h.Add("Cache-Control", "private")
			}
			return next(ctx)
		}
	}
}

// Propagate sets Accept-Language on outbound HTTP requests.
func Propagate(ctx context.Context, h http.Header) {
	if name := Locale(ctx); name != "" {
		h.Set("Accept-Language", name)
	}
}

// Metadata returns a fresh lower-case header map for RPC metadata or events.
// It never forwards cookies, raw preferences or other request headers.
func Metadata(ctx context.Context) map[string]string {
	m := map[string]string{}
	if name := Locale(ctx); name != "" {
		m["accept-language"] = name
	}
	return m
}

// Renderer wraps an existing envelope renderer. Passing nil uses OpenGo's
// EnterpriseRenderer. Use with Middleware on the routes to localize.
func Renderer(base opengo.Renderer) opengo.Renderer {
	if base == nil {
		base = opengo.EnterpriseRenderer{}
	}
	return renderer{base}
}

type renderer struct{ base opengo.Renderer }

func (r renderer) RenderSuccess(c *opengo.Context, status int, message string, data, meta any) any {
	if message != "" {
		if s, err := current(c.Context()).lookup([]string{message}, nil, nil); err == nil {
			message = s
		}
	}
	return r.base.RenderSuccess(c, status, message, data, meta)
}

func (r renderer) RenderError(c *opengo.Context, e *opengo.Error) any {
	state := current(c.Context())
	if state.catalog == nil {
		return r.base.RenderError(c, e)
	}
	// Framework errors and their field slices can be shared between requests.
	out := *e
	out.Fields = slices.Clone(e.Fields)
	if s, err := state.lookup([]string{"error." + e.Code, e.Message}, nil, nil); err == nil {
		out.Message = s
	}
	for i, f := range out.Fields {
		keys := []string{"validation." + f.Field + "." + f.Code, "validation." + f.Code, f.Message}
		if s, err := state.lookup(keys, Data{"Field": f.Field, "Code": f.Code}, nil); err == nil {
			out.Fields[i].Message = s
		}
	}
	return r.base.RenderError(c, &out)
}

// Transport propagates the negotiated locale to outbound HTTP calls made
// with the request context. An explicit outbound language takes precedence.
type Transport struct {
	Base http.RoundTripper // defaults to http.DefaultTransport
}

func (t Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	ctx := req.Context()
	if Locale(ctx) != "" && req.Header.Get("Accept-Language") == "" {
		req = req.Clone(ctx)
		if req.Header == nil {
			req.Header = make(http.Header)
		}
		Propagate(ctx, req.Header)
	}
	return base.RoundTrip(req)
}
