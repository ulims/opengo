# opengo

[Developer guide, v1 contract and release checks](V1.md)

[![CI](https://github.com/ulims/opengo/actions/workflows/ci.yml/badge.svg)](https://github.com/ulims/opengo/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/ulims/opengo.svg)](https://pkg.go.dev/github.com/ulims/opengo)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

opengo is a standalone Go web framework for building HTTP services. It uses
only the Go standard library.

- **Standard HTTP integration.** `*App` implements `http.Handler`. Mount
  existing handlers and use standard middleware through `UseHTTP`.
- **Typed handlers.** `opengo.Handle` binds and validates input, calls your
  application logic, and uses the input and output types to generate OpenAPI 3.1.
  Feature modules can register their own routes through `opengo.Module`.
- **Consistent API responses.** Handlers return errors for central handling.
  The default `APIResponse` envelope carries data, error details and request
  metadata. Applications can provide their own renderer or write raw responses.
- **Request identity.** Middleware propagates request, correlation and trace
  IDs through headers and makes them available to logs and response envelopes.
- **Low-allocation routing.** opengo pools request contexts and uses a
  segment trie to look up routes. See [Performance](#performance).

```
go get github.com/ulims/opengo@latest
```

Requires Go 1.26 or later. opengo follows semantic versioning; until v1.0.0,
minor releases may break APIs, and every break is listed with a migration
note in the [changelog](CHANGELOG.md).

## Quick start

```go
app := opengo.New(opengo.Config{Name: "store-service", Version: "1.4.0", Environment: "production"})

app.Use(
    middleware.ClientIP(cfg.TrustedProxyCIDRs...),
    middleware.RequestID(),
    middleware.Logger(middleware.LoggerConfig{Skip: middleware.SkipInfra}),
    middleware.Recover(),
    middleware.Secure(middleware.SecureConfig{HSTS: cfg.HSTSEnabled}),
    middleware.CORS(middleware.CORSConfig{AllowOrigins: cfg.AllowedOrigins, AllowCredentials: true}),
    middleware.Timing(),
    middleware.Timeout(cfg.RequestTimeout),
)
app.Health(nil, opengo.HealthCheck{Name: "postgres", Check: pool.Ping})

api := app.Group("/api/v1", middleware.Auth(middleware.AuthConfig{Optional: true, Authenticate: verifyJWT}))
api.Register(producthttp.NewModule(products), orderhttp.NewModule(orders))

app.OnShutdown(func(ctx context.Context) error { pool.Close(); return nil })
log.Fatal(app.Start(":8080")) // SIGINT/SIGTERM → graceful drain → hooks
```

The [catalog example](examples/catalog) shows a complete service with separate
domain, application, infrastructure and HTTP transport packages. It includes
authentication, roles, pagination, error mapping and an end-to-end test.

## Routing

| Pattern | Matches | Param |
|---|---|---|
| `/users/me` | static | — |
| `/users/{id}` | one segment | `c.Param("id")` |
| `/orders/{id:[0-9]+}` | regex-constrained segment | `c.Param("id")` |
| `/releases/v{id:[0-9]+}` | literal prefix and regex-constrained value in one segment | `c.Param("id")` |
| `/files/*` | rest of path (chi style) | `c.Param("*")` |
| `/static/{path...}` | rest of path (net/http style) | `c.Param("path")` |

- Lookup priority is static, then prefixed params, then whole-segment params,
  then catch-all. Longer literal prefixes win. Within the same prefix length,
  regex constraints win over plain parameters. The matcher backtracks, so
  `GET /users/me` and `PUT /users/{id}` can coexist.
- A trailing slash doesn't matter: `/users/` matches `/users`.
- `HEAD` falls back to `GET`. `OPTIONS` without a handler returns 204 with an
  `Allow` header. A wrong method returns 405 `METHOD_NOT_ALLOWED`, also with `Allow`.
- Registering the same method and pattern twice panics at startup.

```go
r.Group("/admin", requireAdmin)                     // gin/echo style
r.Route("/stores/{storeID}", func(r opengo.Router) { ... }) // chi style
r.With(rateLimitStrict).POST("/otp", h.sendOTP)     // inline middleware
r.HandleFunc("GET /health/liveness", stdHandler)    // net/http 1.22 pattern
r.Mount("/internal/cache", cacheDashboard)          // any http.Handler, or another *opengo.App
app.Routes()                                        // []RouteInfo for docs, logs and tests
```

Set `RedirectTrailingSlash` to redirect to the registered slash spelling.
Set `RedirectFixedPath` to try a cleaned, case-insensitive path after normal
routing fails. Redirects keep the query string and send 301 for GET and 307
for other methods. Set `DisableMethodNotAllowed` to use the 404 handler on a
method mismatch. Automatic OPTIONS still returns 204 for a known path.

`UseEscapedPath` routes on `URL.EscapedPath()` and takes precedence over
`UseRawPath`. Set `KeepEscapedPathValues` to receive percent escapes in
captured values. To keep encoded segment boundaries through a mount, enable
`UseEscapedPath` on the parent and child apps.

Return `c.Redispatch("/local/path?q=value")` to route a request internally
with its existing method, identity and body. The destination's group and
route middleware run, and the original app-wide middleware invocation
continues. Redispatch restores the calling route on return and bounds
rewrite loops. Call `c.Body()` before decoding if both handlers need to read
the same body.

Use `app.QUERY(path, handler)` or `r.Add(opengo.MethodQuery, path, handler)`
on a router group exposed through `opengo.Router`. OpenAPI 3.1 describes the
operation as `x-query`.

## Handlers

```go
// Classic
func (h *Handler) get(c *opengo.Context) error {
    id, err := c.ParamUUID("id")
    if err != nil {
        return err                       // 400 VALIDATION_FAILED, field "id"
    }
    order, err := h.orders.Get(c.Context(), id)
    if err != nil {
        return err                       // mapped by Config.ErrorMapper when configured
    }
    return c.OK(order)                   // 200 envelope
}

// Typed: bind + validate + call the use case + render
type PlaceOrderInput struct {
    StoreID string `param:"storeID" json:"-" validate:"required,uuid"`
    Tenant  string `header:"X-Tenant-Id" json:"-"`
    DryRun  bool   `query:"dryRun" json:"-"`
    Items   []Item `json:"items" validate:"required,min=1"`
}
r.POST("/stores/{storeID}/orders", opengo.Handle(placeOrder.Execute))  // POST → 201
r.GET("/orders", opengo.Handle(listOrders.Execute))                    // return opengo.Page[T] → meta.pagination
r.DELETE("/orders/{id}", opengo.HandleCommand(cancel.Execute, opengo.WithStatus(204)))

// Typed, with the request at hand (cookies, headers, values from middleware)
r.POST("/sessions", opengo.HandleCtx(func(c *opengo.Context, in LoginInput) (Session, error) {
    s, err := login.Execute(c.Context(), in)
    if err == nil {
        c.SetCookie(&http.Cookie{Name: "sid", Value: s.Token, HttpOnly: true, Secure: true})
    }
    return s, err
}))

// Generic bind inside a classic handler
in, err := opengo.BindAs[PlaceOrderInput](c)
```

`c.Bind` reads the JSON body, then the `param`, `query` and `header` tags
(path values override the body, so a body can't change a path ID), and then
runs validation. JSON decoding is strict: unknown fields, wrong types,
trailing data, a wrong Content-Type (415) and oversized bodies (413) each
return field-level errors.

Binding tags can supply defaults and describe how to parse collections and dates:

```go
type ListInput struct {
    Page  int       `query:"page,default=1" validate:"min=1"`
    Range [2]int    `query:"range,default=0;100" collection_format:"pipes"`
    Day   time.Time `query:"day" time_format:"2006-01-02" time_utc:"true"`
}
```

Defaults apply when a parameter is absent and the destination field is zero.
Use semicolons between collection defaults. For incoming values, slices still
accept repeated and comma-separated values by default. Set `collection_format`
to `multi`, `csv`, `ssv`, `tsv`, or `pipes` to choose an explicit format. Fixed
arrays require the declared number of values. Date fields also accept
`time_location` and the `unix`, `unixmilli`, `unixmicro`, and `unixnano` formats.
Use `GetQuery` and `GetPostForm` to distinguish missing from empty values, and
`QueryMap` and `PostFormMap` to read bracketed keys such as `filter[status]`.
Use `GetQueryArray` and `GetPostFormArray` for repeated values with a presence
check, and `GetQueryMap` and `GetPostFormMap` to check for bracketed values.
`DefaultQuery` and `DefaultPostForm` apply their fallback to absent fields and
preserve explicitly empty values. `QueryDefault` also falls back for empty values.

Use `c.BindWith(&dst, binder)` to select a custom binder per call. For body
decoders, `opengo.BodyBinderFunc(decode)` reads the body once, observes the
request's size limit, and shares cached bytes with subsequent binds.

Use `c.BindForm(&dst)` for advanced URL-encoded or multipart binding. It can
use Go field names, bind into nested structs and pointers, and fill
`map[string]string` or `map[string][]string`. A scalar map entry uses the
last value. Use `form:"-"` to exclude a field. `opengo.MapFormWithTag` maps
an existing value map with any struct tag and leaves validation to the caller.
For typed handlers, `Config.AdvancedFormMapping` enables this mapping for
form bodies and bodyless GET and HEAD requests. Advanced query binding
prefers `query` tags and falls back to `form` tags. Generated OpenAPI derives
its form field names from explicit tags.

Types can implement `UnmarshalParam(string) error` to parse incoming parameters.
Use `query:"id,parser=encoding.TextUnmarshaler"` or the same option on another
binding tag to select `UnmarshalText` explicitly. With both hooks present,
advanced mapping prefers `UnmarshalParam` by default. The existing tagged
binder retains its implicit `UnmarshalText` precedence.

Response helpers: `OK`, `Created`, `Accepted`, `Success`, `SuccessMeta`,
`Paginated` (with `OffsetPage` or `CursorPage`), `NoContent`, `JSON` (no
envelope), `String`, `Blob`, `Stream` and `Redirect`.

## Codecs and rendering

The core handles JSON, XML and plain text using the standard library.
For translated API responses, validation errors, locale negotiation and
message extraction, see the [optional i18n module](integrations/i18n)
and its [embedded catalog example](integrations/i18n/examples/store).

Opt into [YAML](integrations/yaml), [TOML](integrations/toml),
[Protocol Buffers](integrations/protobuf), [BSON](integrations/bson), or
[MessagePack](integrations/msgpack) by importing its Go module.

```go
import (
    "github.com/ulims/opengo"
    "github.com/ulims/opengo/integrations/toml"
    "github.com/ulims/opengo/integrations/yaml"
)

app := opengo.New(opengo.Config{
    YAML: yaml.Codec{},
    Codecs: map[string]opengo.MediaCodec{
        opengo.MIMETOML: toml.Codec{},
    },
})
```

`c.Bind` selects a decoder using `Content-Type`, applies the body size limit,
and validates the decoded input. Use `c.BindPlain` for an explicit plain-text
body and `c.Encode(status, mediaType, value)` for an explicitly selected
registered response codec. `c.Negotiate` picks a response format using `Accept`.
Use `Negotiation.Offered` to limit the formats for a route, for example when a
response type must implement `proto.Message`. `Negotiation.CodecData` can supply
a different value for each registered format. JSON stays the default when the
client sends no `Accept` header. Use `c.SetAccepted` to set ordered media ranges
for the current request while preserving its incoming `Accept` header. Call
`c.SetAccepted()` to resume header-based negotiation.

Use `Config.JSON` with [Sonic](integrations/sonic), [jsoniter](integrations/jsoniter)
or [go-json](integrations/gojson) to opt into an alternate JSON codec per app.
`opengo.H` is a dynamic map response that works with both `c.JSON` and `c.XML`.

Register Protocol Buffers as `opengo.MIMEProtobuf` (`application/x-protobuf`) and
MessagePack as `opengo.MIMEMsgPack` (`application/msgpack`). For clients using
`application/protobuf` or `application/x-msgpack`, register the same codec under
those media types as well. YAML uses `Config.YAML` for all supported YAML media
types. Each codec module can be tested with `go test ./...` from its directory.

- `c.IndentedJSON` formats JSON, `c.ASCIIJSON` escapes non-ASCII characters,
  and `c.PureJSON` writes JSON with HTML escaping disabled. `c.SecureJSON`
  prefixes top-level arrays using `Config.SecureJSONPrefix`.
- `c.JSONP(status, callback, value)` takes an explicit JavaScript callback.
  Use a fixed name or an application-defined allowlist when accepting one from
  a request.
- `c.Render` buffers a per-response renderer's output before sending headers.
  `c.PDF` serves pre-encoded PDF bytes. `c.DataFromReader` streams a reader
  with optional headers and a known or unknown length.
- `app.SetHTMLDelims` configures template delimiters before loading templates.
  `Config.ReloadHTML` reparses loaded templates per response during development.

## Errors

```go
return opengo.Validation("...")              // 400 VALIDATION_FAILED
return opengo.ValidationFields("...", opengo.FieldError{Field: "email", Code: "email", Message: "..."})
return opengo.Unauthorized("...")            // 401
return opengo.Forbidden("...")               // 403
return opengo.NotFound("Order", id)          // 404 "Order with id … not found"
return opengo.Conflict("...")                // 409
return opengo.BusinessRule("...")            // 422 BUSINESS_RULE_VIOLATION
return opengo.TooManyRequests("...")         // 429
return opengo.External("ledger", "...")      // 502
return opengo.ServiceUnavailable("...")      // 503
return opengo.Internal("...").WithInternal(err) // cause is logged, never sent
```

Any other error becomes a 500 whose message hides the cause.
`context.DeadlineExceeded` becomes 504, and client cancellation becomes 499
with nothing written. Legacy codes such as `ResourceNotFoundException` are
normalized by `NormalizeErrorCode`.

Use `Config.ErrorMapper` to translate your application's domain errors into
HTTP responses. Return nil to let opengo apply its built-in error mapping.

```go
opengo.Config{ErrorMapper: func(err error) *opengo.Error {
    if errors.Is(err, ErrOrderNotFound) {
        return opengo.NotFoundMessage("Order not found")
    }
    return nil
}}
```

## Middleware (`github.com/ulims/opengo/middleware`)

Routing happens before any middleware runs, so app-wide middleware (`app.Use`)
already sees `c.Route()`, `c.RoutePattern()` and path parameters, as in gin.
Unmatched requests still pass through it (with no route), so CORS, logging and
metrics cover 404s and 405s. A middleware that rewrites the request method
(method override) is routed again.

| Middleware | Behavior |
|---|---|
| `ClientIP(cidrs...)` | Resolves the client IP using `X-Forwarded-For` from trusted proxies |
| `ClientIPWithConfig(cfg)` | Configures client IP headers and trusted proxies. Set `TrustForwardedScheme` to use the last `X-Forwarded-Proto` value from a trusted peer in `c.Scheme()`. `RequireTrustedPlatformPeer` applies the same peer check to a platform header |
| `RequestID(cfg)` | Resolves request, correlation and trace IDs. Use `OnIdentity` to copy them to application context keys |
| `Logger(cfg)` | Logs requests with `slog` and sets the level based on status. Supports exact path exclusions and opt-in query logging |
| `ErrorLogger(cfg)` | Reports errors explicitly added with `c.RecordError`. It can filter by error type |
| `Recover(cfg)` | Recovers panics and exposes an `OnPanic` hook for reporting them |
| `CustomRecovery(handler)` / `CustomRecoveryWithWriter(out, handler)` | Let the recovery handler write a response or return an error for the app to render. The writer variant directs panic diagnostics to `out` |
| `Secure(cfg)` | Sets configurable security headers |
| `CORS(cfg)` | Configures cross-origin access with exact origins or patterns such as `https://*.example.com` |
| `Timing()` | Sets the request timing header before writing the response |
| `Timeout(d)` / `OverrideTimeout(d)` | Set or override request deadlines and skip WebSocket upgrades. Routes can also set `.Timeout(d)` |
| `Trace(cfg)` | W3C `traceparent` propagation and span IDs, with a `Tracer` hook for exporters (see Tracing) |
| `BodyLimit(n)` | Sets a route or group body limit for framework readers and downstream `r.Body` readers. Declared lengths over the limit get 413 before reading. Streamed reads past the limit produce 413 while the response is uncommitted |
| `ETag(cfg)` | Hashes successful GET bodies (SHA-256), sets `ETag` and answers matching `If-None-Match` requests with 304. Respects a handler's existing `ETag`. Streams, errors and bodies over `MaxBody` pass through. Tags are weak by default. Register this middleware inside `Gzip` when using both |
| `CSRF(cfg)` / `CSRFToken(c)` | Provides double-submit cookie protection for cookie-authenticated forms and browser apps. Compares the `X-CSRF-Token` header or `_csrf` form field in constant time and returns 403 `CSRF_TOKEN_INVALID` on failure |
| `CrossOrigin(trusted...)` | Token-free CSRF protection for modern browsers via the standard library's `http.CrossOriginProtection` (`Sec-Fetch-Site`, then `Origin` vs `Host`) |
| `Auth(cfg)` | Calls an application-provided authenticator. Optional mode allows requests without credentials and returns 401 for invalid credentials |
| `RequireAuth[P]()`, `RequireRoles[P](rolesOf, roles...)` | Require a typed principal or one of the specified roles |
| `Gzip(cfg)` | Compresses JSON, text, JS and SVG at or above `MinLength` (1 KiB), including error envelopes. Uses pooled writers and skips SSE, `Range` requests and bodies that are already encoded |
| `RateLimit(cfg)` | Per-instance token bucket with `X-RateLimit-*` and `Retry-After` headers. Set `MaxKeys` to cap stored buckets. At capacity, new keys receive 429 until idle buckets are reclaimed |
| `BasicAuth(realm, accounts)` | Validates credentials in constant time and stores a `BasicPrincipal` |
| `BasicAuthForProxy(realm, accounts)` | Challenges with `Proxy-Authenticate` and status 407. Use `middleware.ProxyPrincipal(c)` to read the authenticated proxy user |

Use `UseHTTP` to add any `func(http.Handler) http.Handler` middleware,
including existing telemetry, caching or distributed rate limiting:

```go
app.UseHTTP(telemetryMiddleware)
api.UseHTTP(distributedRateLimitMiddleware)
```

`UseHTTP` middleware sees the final status code: errors further down the
chain are rendered inside it.

Use `middleware.Default(cfg)` for an app with access logging and panic recovery
already installed. Set `Config.Logger` to a `slog.TextHandler`-backed logger for
structured console output, or use `LoggerConfig.Output`, `Formatter` and `Color`
for formatted console logs. To collect
errors for reporting without writing a response, use `c.RecordError(err, kind,
metadata)` and read them with `c.RecordedErrors(mask)`. Returned handler errors
still follow the usual error handling path.

### Request limits and proxy deployments

- For a directly exposed app, `c.RealIP()` uses the transport peer. Leave
  forwarding middleware off when clients connect directly.
- Behind a reverse proxy chain, use `app.Use(middleware.ClientIP("10.0.0.5", "10.0.0.6"))`
  with the addresses of the proxies you control. Configure the ingress to
  overwrite forwarding headers it owns or append its observed peer to the
  forwarding chain. Enable `TrustForwardedScheme` only if the trusted peer
  sets or appends the effective scheme. The first configured forwarding
  header present takes precedence. Unusable entries stop the trust walk.
- For an isolated platform edge, set `PlatformHeader` to the header the
  platform overwrites. If you can identify the immediate edge peers, also
  set `RequireTrustedPlatformPeer: true` and configure `TrustedProxies` or
  `TrustUnixSocket`. The legacy setting without that check requires ingress
  that is reachable exclusively through the platform.

`Config.BodyLimit` is the default for framework readers. Use `BodyLimit`
middleware or `.BodyLimit(n)` on routes that need to bound downstream
`net/http` readers, including an app mounted behind that middleware. Install
the middleware before downstream code reads the body. A later limit can
tighten an installed reader. For streamed requests, the server discovers an
overflow when a handler reads past the budget. Read and handle body errors
before writing a response if the client should receive 413.

Install a per-IP `RateLimit` after client IP middleware. Setting `MaxKeys`
bounds bucket cardinality for that middleware instance. Existing keys keep
their budgets when new keys are rejected, and idle keys are reclaimed lazily.

## Migrating from chi

| chi | opengo |
|---|---|
| `chi.NewRouter()` | `opengo.New(cfg)` |
| `r.Use(mw)` (std) | `r.UseHTTP(mw)` (or a native `opengo.Middleware`) |
| `r.Route / r.Group / r.With / r.Mount` | same names (`Group` takes a prefix) |
| `r.Get(p, http.HandlerFunc)` | `r.GET(p, opengo.WrapFunc(h))` or a native handler |
| `r.Handle("GET /x", h)` | unchanged |
| `chi.URLParam(r, "id")` | `opengo.URLParam(r, "id")` |
| `chi.RouteContext(ctx).RoutePattern()` | `opengo.RoutePattern(r)` |
| `r.NotFound(h)` | `app.NoRoute(opengo.WrapFunc(h))`. A JSON 404 envelope is built in |

Route registration helpers that accept an interface with
`HandleFunc(string, http.HandlerFunc)` can take an `*opengo.App` or
`opengo.Router` directly. Use `UseHTTP` for existing standard middleware and
`opengo.WrapHandler` or `opengo.WrapFunc` to adapt handlers as you migrate routes.

## Framework features

### OpenAPI 3.1 from your handlers

```go
api.POST("/stores/{storeID}/products", opengo.Handle(uc.Create, opengo.WithMessage("Product created"))).
	Name("products.create").Summary("Create a product").Tags("products").Security("bearerAuth").
	Response(409, "Duplicate name", nil)

app.ServeOpenAPI("/openapi.json", opengo.OpenAPIConfig{Title: "Catalog", BearerAuth: true})
```

The `Handle[In, Out]` types produce the spec:

- `param`, `query` and `header` tags become parameters. Other JSON fields become the request body. `form` tags become a form body, multipart when the struct has a file field.
- `validate` tags map to `minLength`/`maxLength`, `minimum`/`maximum`, `minItems`/`maxItems`, `enum` and `format: uuid|email`. Regex route params become a `pattern`.
- Responses are wrapped in the real envelope (`SuccessEnvelope` and `ErrorResponse` components). `Page[T]` is documented as `data: T[]` with `meta.pagination`.
- Typed inputs add 400, `.Security` adds 401 and 403, and `.Response(...)` adds any other status.
- Struct tags `doc:"…"` and `example:"…"` set descriptions and examples.
- `.Hide()`, `.Deprecated()` and `.OperationID()` are respected. Route names are used as operation IDs.

Health probes and the spec route are hidden. The document is built once, on the first request.

### Per-route settings

Settings live on the route, next to the handler, instead of in separate
middleware stacks:

```go
api.POST("/ai/chat", h.chat).Timeout(2 * time.Minute)      // replaces the app-wide deadline; client disconnects still cancel
api.POST("/uploads", h.upload).BodyLimit(50 << 20)          // raises or lowers Config.BodyLimit; 413 before reading
api.DELETE("/stores/{id}", h.del).Use(audit).Meta("scope", "stores:admin")
api.POST("/orders", opengo.Handle(place.Execute)).Errors(ErrOutOfStock, ErrStoreClosed) // documented in OpenAPI

// Middleware reads route metadata, so one policy serves every route:
func requireScope(next opengo.HandlerFunc) opengo.HandlerFunc {
    return func(c *opengo.Context) error {
        if need, _ := c.Route().Value("scope").(string); need != "" && !hasScope(c, need) {
            return opengo.Forbidden("missing scope " + need)
        }
        return next(c)
    }
}
```

Routes without settings pay nothing: dispatch checks one flag.

### Named routes, deprecation

```go
api.GET("/orders/{id}", h).Name("orders.get")
url, _ := app.URL("orders.get", "id", orderID) // path-escaped
api.GET("/v1/orders", h).Deprecated("Wed, 01 Jul 2027 00:00:00 GMT") // Deprecation + Sunset headers
```

### Metrics (`github.com/ulims/opengo/metrics`)

Prometheus-format RED metrics with no dependencies, labelled by method,
route pattern (never the raw path, so cardinality stays bounded) and status:

```go
m := metrics.New(metrics.Config{Namespace: "catalog", ConstLabels: map[string]string{"service": "store"}})
app.Use(m.Middleware())                       // first, so it sees final statuses
app.GET("/metrics", m.Endpoint())             // or serve m.Handler() on an internal port
```

It exports `http_requests_total`, `http_request_duration_seconds` (histogram),
`http_response_size_bytes_total`, `http_requests_in_flight` and Go runtime
gauges. Recording takes about 100 ns and allocates nothing (series live in a
copy-on-write map read without locks). Existing Prometheus middleware can
be added through `UseHTTP`.

### Tracing (`middleware.Trace`)

W3C Trace Context without the OpenTelemetry SDK:

```go
app.Use(middleware.RequestID(), middleware.Trace(middleware.TraceConfig{
    Untrusted: false,  // true at internet-facing edges: start fresh traces
    Tracer:    myOTelAdapter, // optional: export spans
}))

sc, _ := middleware.SpanFrom(ctx)          // in a use case
middleware.InjectTrace(ctx, outReq.Header) // propagate to the next service
```

It continues an incoming `traceparent` (or starts a trace, reusing an
existing 32-hex trace or UUID request ID so old IDs stay linked), gives each
request its own span ID, and makes the trace ID the identity's `TraceID`: the
envelope's `traceId`, logs and `X-Trace-Id` all match the distributed trace.
A `Tracer` gets `Start` before the handler and an end callback once the status
and route pattern are final, which is all an OpenTelemetry or Jaeger adapter
needs. Overhead is about 0.5 µs and 2 allocations.

The span travels with `c.SetContextValue`, a deferred `context.WithValue`
that any middleware can use: values reach `c.Context()` only when code asks
for it, together with identity and principal, so middleware no longer copies
the request on every call.

### Test client (`github.com/ulims/opengo/opengotest`)

```go
tc := opengotest.New(t, app).WithHeader("X-Tenant-Id", "acme")
var p ProductDTO
tc.POST("/api/v1/stores/"+storeID+"/products").Bearer(tok).JSON(body).
	Expect(201).ExpectMessage("Product created").Data(&p)
tc.GET("/api/v1/stores/bad/products").Expect(400).
	ExpectErrorCode(opengo.CodeValidationFailed).ExpectField("storeID", "uuid")
```

### Additional features

| | |
|---|---|
| Files | `Static`, `StaticFS`, `StaticFile` and `StaticFileFS` register files or file trees. `Static` confines disk lookups to its configured root. `StaticFSWithOptions(..., opengo.StaticOptions{ListDirectories: true})` enables listings when there is no index. Seekable files support ranges and conditional requests |
| Forms | `form:"..."` binding for urlencoded and multipart, including `*multipart.FileHeader` and `[]*multipart.FileHeader`. Both upload save helpers stage the file before publishing it. `SaveUploadedFileWithMode` sets permissions for newly created directories, subject to umask |
| Body | `c.Body()` caches the body, so you can verify a webhook signature and still `Bind` |
| Streaming | `c.SSE().Send(SSEvent{...})`, `c.Stream` and `c.StreamSteps` for callback-based writing and flushing |
| Cookies | `c.Cookie`, `c.SetCookie` (defaults: `HttpOnly`, `SameSite=Lax`, `Path=/`), `c.DeleteCookie` |
| Goroutines | `c.Copy()` returns a detached snapshot with params, principal and store, and writes to it are discarded |
| Routing | `Match(methods, ...)`, custom methods with `Add`, `NoRoute`, `NoMethod`, `Config.UseRawPath`, `Config.CleanPath` |
| JSON | `Config.JSON` lets you plug in any codec (sonic, go-json, json/v2) |
| Rendering | `c.XML`, `c.YAML` (with a `Config.YAML` codec; opengo stays stdlib-only), `c.HTML` with `LoadHTMLGlob` / `LoadHTMLFiles` / `LoadHTMLFS` (embed.FS) / `SetHTMLTemplate` / `SetFuncMap`. Templates render into a buffer, so a template error is a clean 500, never half a page |
| Negotiation | `c.Negotiate(status, opengo.Negotiation{Data: v, HTMLName: "page"})` picks JSON, XML, YAML or HTML from `Accept` (q-values, wildcards, most-specific match wins), sets `Vary: Accept`, and answers 406 `NOT_ACCEPTABLE` when nothing fits. `c.NegotiateFormat(offers...)` returns just the choice |
| Binding | `Bind` picks JSON, XML, YAML or forms from `Content-Type`. Also `BindXML`, `BindYAML`, and `BindURI` with gin-style `uri:"id"` tags (same as `param:"id"`). `c.SetBodyLimit(n)` overrides the limit for one request |
| WebSocket | `github.com/ulims/opengo/websocket`: a dependency-free RFC 6455 implementation. `websocket.Handler(Upgrader{}, fn)` upgrades a route; same-origin check by default, subprotocols, fragmentation, automatic pong, close handshake with codes, UTF-8 validation, read limit, and concurrency-safe writes. `websocket.Dial` is a client for tests and services |
| Profiling | `github.com/ulims/opengo/pprof`: `pprof.Register(adminGroup, "", authMiddleware)` mounts Go's profiler under any prefix |
| Server | `ServerConfig.H2C`, `StartTLS`, `"unix:/path"` addresses, `StartFD(ctx, fd)` for inherited listeners and graceful shutdown with `OnShutdown` hooks. HTTP/3 is available through the [opt-in module](integrations/http3) |

`Static` supports relative symlinks that stay within the configured directory.
For APIs that accept an `fs.FS`, pass `os.Root.FS()` and keep the root open for
as long as it serves files if you need the same confinement.

`App.ServeHTTP` removes multipart temporary files created during the request
after the outermost opengo handler and middleware finish. Save uploads before
returning if you need them later. If you pass opengo a request with a multipart
form already parsed, the caller owns that form's cleanup.

The upload helpers stage each copy in the destination directory and publish it
with a single rename. A successful save replaces an existing regular file and
preserves its permission bits. The helpers reject symlink destinations. Rename
atomicity depends on the operating system and filesystem.

## Performance

See the [Gin feature matrix](GIN_PARITY.md) for feature coverage, opt-in modules
and the verification results against the local Gin checkout.

The earlier baseline below was measured with `cd benchmarks && go test -bench . -benchmem`.
The benchmarks use gin's GitHub API route table (203 routes) and run against gin v1.12 and
chi v5. Figures are the median of five runs on the dev machine.

| Benchmark | opengo | gin | chi |
|---|---|---|---|
| Static route | 91 ns, 0 allocs | 62 ns, 0 allocs | 389 ns, 2 allocs |
| 5 params | 185 ns, 0 allocs | 165 ns, 0 allocs | 1,012 ns, 4 allocs |
| All 203 GitHub routes | 38.5 µs, 0 allocs | 35.9 µs, 0 allocs | 318 µs, 740 allocs |
| 4 middleware | 101 ns, 0 allocs | 96 ns, 0 allocs | — |
| JSON response | 534 ns, 1 alloc | 466 ns, 3 allocs | — |
| Full enterprise envelope | 800 ns, 1 alloc | — | — |
| 404 | 378 ns, 0 allocs (full JSON envelope) | 107 ns (plain text) | — |

What keeps the numbers down:

- The router is a segment trie. It has fixed method slots and first-byte child indexes, switching to a 256-bucket table on wide fan-out. It allocates nothing on the hot path.
- Contexts are pooled. Identity, principal and client IP live on the `Context` and are copied into `context.Context` only when something actually asks (`c.Context()`, `c.Request()`, bridging to net/http).
- Encode buffers are pooled. The envelope is encoded by hand, and a test checks the output byte for byte against `encoding/json`. The string escaper is table-driven and fuzz-tested against `encoding/json`.
- Framework errors (404, 405, 413…) carry a pre-encoded envelope head, and each pooled `Context` reuses its formatted timestamp within the same millisecond.
- Tests enforce the zero-allocation guarantees (`TestZeroAllocHotPaths`).

The 404 benchmark includes rendering the default JSON envelope with request
metadata.

## Configuration

| Field | Default | Notes |
|---|---|---|
| `Mode` | `ReleaseMode` | `DebugMode` reloads loaded templates and reports route registrations |
| `Name`, `Version`, `Environment`, `InstanceID` | — | rendered in the envelope and logs |
| `Renderer` | `EnterpriseRenderer{}` | or `MinimalRenderer{}`, or your own |
| `ErrorMapper` | — | domain error → `*opengo.Error` |
| `ErrorHandler` | — | replaces error rendering entirely |
| `IdentityFunc` | `opengo.IdentityFrom` | read IDs from your own context keys |
| `Validator` | built-in tags | Use `opengo.ValidatorFunc` or the optional [go-playground integration](integrations/playground) |
| `BodyLimit` | 4 MiB | `-1` = unlimited |
| `MaxMultipartMemory` | 32 MiB | larger parts spill to disk |
| `JSON` | `StdJSON{}` | `JSONCodec` |
| `JSONUseNumber` | `false` | Decode untyped numbers as `json.Number`. Custom decoders must expose `UseNumber()` |
| `UseRawPath`, `UseEscapedPath`, `KeepEscapedPathValues`, `CleanPath` | `false` | Control escaped path matching, parameter decoding and path cleaning |
| `RedirectTrailingSlash`, `RedirectFixedPath`, `DisableMethodNotAllowed` | `false` | Opt into canonical redirects or a 404 fallback for method mismatches |
| `AllowUnknownFields` | `false` | strict JSON |
| `AdvancedFormMapping` | `false` | Enable implicit fields, nested structs and maps in form and query binding |
| `Logger` | `slog.Default()` | |
| `Server` | safe timeouts | `ReadHeaderTimeout` 10s, `IdleTimeout` 120s, `ShutdownTimeout` 15s, `DrainDelay` |

When one app serves HTTP on multiple listeners or transports, use a shared
shutdown context and wait for all serve calls to return before exiting.
Readiness drops when shutdown starts.
After the drain delay, HTTP stops admitting requests. On timeout, opengo
cancels request contexts and closes the standard server's tracked connections.
Cleanup hooks run in reverse registration order after every transport drains
and its serve loop stops. A failed drain skips cleanup hooks. Use a new app
after an incomplete shutdown. Applications that own detached or hijacked
connections manage their closure.

Built-in validation tags: `required`, `min`, `max`, `len`, `oneof`, `uuid`
and `email`. Add more with `opengo.DefaultValidator().RegisterRule(...)`.
Rules other than `required` skip zero values. Nested structs report dotted
field names. The default validator checks struct elements in top-level slices
and arrays and reports paths such as `[0].email`.

## Notes

- `opengo.New` gives each app its own configuration. Use `Config.Environment`
  for deployment metadata and `Config.Mode` for release, debug or test
  behavior. Debug mode reloads templates and calls `Config.DebugRoute` if
  configured. Use `ModeFromEnv()` to read `OPENGO_MODE`, or use
  [`opengos`](opengos/) for an opt-in shared app. Use
  `opengotest.NewContext(t, app, req)` for direct handler tests with matched
  route parameters. `c.AddParam` can inject parameters into a fixture. Use
  `opengotest.New` to exercise the complete chain.
- Use `app.Routes()` to list registered routes, and `route.HandlerName()` or
  `route.MiddlewareNames()` to inspect a registration. On a matched request,
  `c.Handler()` returns the handler before middleware wrapping.
- `opengo.Value[T](c, key)` reads a typed request value, `MustValue[T]` requires
  it, and `c.Delete(key)` removes it from the request store. Use
  `SetValue`, `GetValue`, `DeleteValue`, and `opengo.ValueForKey[T]` for
  comparable keys. Use `c.AsContext()` to pass a snapshot of local values
  with the request's deadline and cancellation. `c.Err()` reports the handler
  error, and the context returned by `c.AsContext()` reports cancellation.
- `*Context` is pooled. Don't keep it after the handler returns. For
  background work, use `c.Copy()` or `context.WithoutCancel(c.Context())`.
- Global `app.Use` middleware runs after route lookup and also wraps 404 and
  405 responses. On matched routes, `c.RoutePattern()` is available to both
  global and group middleware.
- `ResponseWriter` supports `Flush`, `Hijack` (WebSockets), `Pusher` (where
  the transport supports server push) and
  `http.ResponseController`.
