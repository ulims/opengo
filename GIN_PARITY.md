# Gin feature matrix

This comparison uses the opengo workspace and the [local Gin checkout](<C:/Users/Public/gin>), which identifies itself as v1.12.0 at commit `c46982b`. It covers Gin's own Go modules and APIs. The external `gin-contrib` ecosystem was outside the comparison. **Covered** means an application can accomplish the same task with an opengo API. Gin handlers, middleware, and defaults have their own migration considerations.

All 42 audited areas now have an opengo equivalent. Ten opt-in modules cover five additional wire formats, three alternate JSON codecs, advanced validation, and HTTP/3. The [core module](go.mod) has zero third-party dependencies. The matrix records differences in defaults, API shape, and platform support that matter during migration.

The [production readiness audit](PRODUCTION_READINESS.md) covers lifecycle,
security assurance, and upgrade gates.

| Status | Meaning |
|---|---|
| Covered | Available in opengo or a standard-library-only package in the core module. Per-app or per-route settings may be required. |
| Opt-in module | Available in a separate Go module shipped in the checkout. Import and configure it explicitly. |
| Partial | The common use case works. The row identifies Gin behavior that still requires application code or a migration change. |
| Missing | No built-in opengo equivalent for the specified capability. |

## Routing and transport

| Gin capability | Status | opengo equivalent or remaining difference |
|---|---|---|
| Route registration, groups, custom methods, `Any`, `Match` and `QUERY` | Covered | Use `Router`, `Group`, `Match`, `Any`, `App.QUERY` or `Add(opengo.MethodQuery, ...)`. `QUERY` appears as `x-query` in opengo's OpenAPI 3.1 output. [Registration](group.go) |
| Segment parameters, literal prefixes and catch-alls | Covered | Use `{id}`, `v{id}`, and `{path...}` or `*`. opengo also supports regex constraints and backtracking among candidates. Gin's `:id` and named `*path` patterns need translation. [Router](tree.go) |
| Slash redirects, cleaned and case-correct redirects | Covered | Enable `RedirectTrailingSlash` or `RedirectFixedPath`. The default accepts either trailing-slash spelling and keeps route matching case-sensitive. [Routing options](routing_options.go) |
| Raw or escaped paths, optional parameter decoding, extra-slash cleanup | Covered | Use `UseRawPath`, `UseEscapedPath`, `KeepEscapedPathValues` and `CleanPath`. Enable escaped matching in both apps to retain encoded segment boundaries through an opengo mount. [Configuration](app.go) |
| 404 and 405 handlers | Covered | Use `NoRoute` and `NoMethod`. opengo defaults to a JSON 405 with `Allow` for method mismatches, and supports a 404 fallback via `DisableMethodNotAllowed`. Automatic OPTIONS and HEAD-to-GET fallback are opengo defaults. [Dispatch](app.go) |
| Internal path rewrite and dispatch | Covered | Return `c.Redispatch("/new?x=y")`. Destination group and route middleware run within the original app-wide middleware invocation. opengo bounds loops and restores the caller's route and request on return. [Redispatch](routing_options.go) |
| Standard `net/http` handlers and middleware | Covered | `App` is an `http.Handler`. Use `UseHTTP`, `WrapHandler`, `WrapFunc` and `Mount`. Wrapped handlers can read route parameters with `Request.PathValue`. [HTTP adapters](app.go) |
| Handler names and route listing | Covered | Use `App.Routes`, `Route.Handler`, `HandlerName` and `MiddlewareNames`. Handler names for adapters describe the wrapper function. [Route introspection](route.go) |
| HTTP, TLS, h2c, Unix sockets, supplied listeners, inherited descriptors | Covered | Use `Start`, `StartTLS`, `ServerConfig.H2C`, `StartContext(ctx, "unix:…")`, `Serve` or `StartFD`. An inherited listener was exercised on Linux. [Server](server.go) |
| HTTP/3 over QUIC | Opt-in module | [`integrations/http3`](integrations/http3/README.md) serves an app on UDP with quic-go and uses opengo's readiness, drain delay and shutdown hooks. |

## Binding and validation

| Gin capability | Status | opengo equivalent or remaining difference |
|---|---|---|
| JSON, XML, plain text, URL-encoded and multipart bodies | Covered | `Bind` dispatches by content type. Use `BindBody`, `BindXML` and `BindPlain` for explicit formats. JSON rejects unknown fields by default. `AllowUnknownFields` and `JSONUseNumber` configure JSON decoding per app. [Binding](bind.go) |
| Query, URI, header and multipart file binding | Covered | Use `query`, `param` or `uri`, `header`, and `form` tags. `BindQuery`, `BindURI` and `BindHeader` select individual sources. `FormFile` and `MultipartForm` expose uploads. [Binding](bind.go) · [Form helpers](extras.go) |
| Query and form lookup helpers | Covered | `GetQueryArray`, `GetPostFormArray`, `GetQueryMap` and `GetPostFormMap` report presence. `DefaultQuery` and `DefaultPostForm` preserve explicitly empty values. |
| Defaults, fixed arrays, collection separators, custom dates and Unix timestamps | Covered | Use `default=`, `collection_format`, `time_format`, `time_location` and `time_utc`. opengo defaults fill an absent value only while the destination field is zero. Untagged collection format uses opengo's existing repeated and comma-separated slice behavior. [Binding examples](README.md#handlers) |
| Repeated body binding and custom binders | Covered | Use `c.Body()` before decoding if the raw body will be reused. `BindWith` selects an application binder, and `BodyBinderFunc` receives size-limited cached bytes. The return-error workflow replaces Gin's separate aborting and non-aborting bind helpers. [Binding](bind.go) |
| Automatic mapping into untagged fields and nested pointers, form-to-map targets, and `MapFormWithTag` | Covered | Use `BindForm` or enable `Config.AdvancedFormMapping` for typed form and query binding. Use `MapFormWithTag` for an existing map of values. Standard opengo binding retains its explicit source-tag defaults. [Advanced form mapper](form_mapping.go) |
| Custom scalar parameter parsing | Covered | Implement `BindUnmarshaler.UnmarshalParam` or select `parser=encoding.TextUnmarshaler` on the binding tag. Advanced mapping prefers `UnmarshalParam` when both hooks exist. Standard tagged binding preserves implicit `UnmarshalText` precedence. [Parameter parsers](bind.go) |
| Basic validation and validation of top-level struct slices and arrays | Covered | opengo ships a dependency-free `TagValidator` with custom rules and indexed field errors, plus the `Validate() error` hook. For an app that deliberately skips tag validation, supply a no-op `ValidatorFunc`. [Validator](validate.go) |
| Cross-field rules, collection element rules, struct-level callbacks and Gin `binding` tags | Opt-in module | Use [`integrations/playground`](integrations/playground/README.md) with `playground.New("binding")` or `playground.New("validate")`. Configure extra rules through `Engine()`. |
| YAML | Opt-in module | Use [`integrations/yaml`](integrations/yaml/codec.go) as `Config.YAML` for binding, responses and negotiation. |
| TOML | Opt-in module | Register [`integrations/toml`](integrations/toml/codec.go) under `opengo.MIMETOML`. |
| Protocol Buffers | Opt-in module | Register [`integrations/protobuf`](integrations/protobuf/codec.go) under `opengo.MIMEProtobuf`. Use generated message types. |
| BSON | Opt-in module | Register [`integrations/bson`](integrations/bson/codec.go) under `opengo.MIMEBSON`. |
| MessagePack | Opt-in module | Register [`integrations/msgpack`](integrations/msgpack/codec.go) under `opengo.MIMEMsgPack` and add `application/x-msgpack` if clients need that alias. |
| Alternate JSON libraries | Opt-in module | Choose [Sonic](integrations/sonic/codec.go), [jsoniter](integrations/jsoniter/codec.go) or [go-json](integrations/gojson/codec.go) through `Config.JSON`. The selection is per app, with strict decoding and `JSONUseNumber` supported. |

Registered codecs use `Bind` for incoming bodies, `Encode` for explicitly selected responses, and `Negotiate` for `Accept` selection. Set `Negotiation.Offered` when an endpoint supports a subset of the app's registered formats. [Codec configuration](README.md#codecs-and-rendering)

## Rendering, files and request helpers

| Gin capability | Status | opengo equivalent or remaining difference |
|---|---|---|
| Raw, indented, ASCII, unescaped and prefix-protected JSON, plus JSONP | Covered | `JSON`, `IndentedJSON`, `ASCIIJSON`, `PureJSON`, `SecureJSON` and `JSONP`. JSONP takes an explicit validated callback name. `Config.SecureJSONPrefix` controls the array prefix. [Rendering helpers](render_options.go) |
| XML, text, redirects, byte data and PDF | Covered | Use `XML`, `String`, `Redirect`, `Blob` and `PDF`. For printf-style text, format it before calling `String`. |
| XML serialization of a dynamic `gin.H` map | Covered | Use `opengo.H` to render a JSON object or an XML `<map>`. XML keys are validated and emitted in sorted order. [Dynamic responses](dynamic_response.go) |
| Buffered custom rendering, `Accept` negotiation and HTML templates | Covered | `Render` accepts a per-response renderer. `Negotiate` handles media type preferences, and `SetAccepted` sets a request-local override. `LoadHTMLFiles`, `LoadHTMLGlob`, `LoadHTMLFS`, `SetHTMLDelims` and `ReloadHTML` cover template setup and development reload. [Rendering](render.go) |
| Reader streaming, per-step flush and server-sent events | Covered | Use `DataFromReader`, `Stream`, `StreamSteps` and `SSE().Send`. `StreamSteps` propagates cancellation, callback errors and flush errors. [Streaming](render_options.go) · [SSE](extras.go) |
| Static files, directory index and listing, attachments and ranges | Covered | `Static`, `StaticFS`, `StaticFileFS`, `FileFS` and `Attachment` use `io/fs`. Enable directory listings through `StaticFSWithOptions`. Seekable files support ranges through `http.ServeContent`. Legacy `http.FileSystem` handlers can be mounted through `net/http`. [Files](files.go) |
| Upload saving and directory permissions | Covered | `SaveUploadedFileWithMode` sets modes on newly created directories, subject to umask. Both upload helpers open the destination through `os.Root`. [Upload helpers](extras.go) |
| Cookies, HTTP headers, content type and upgrade checks | Covered | `Cookie`, `SetCookie(*http.Cookie)`, `DeleteCookie`, `Header`, `SetHeader`, `ContentType` and `IsWebSocket`. Set SameSite on the cookie rather than via request context defaults. [Request helpers](context.go) · [Cookies](extras.go) |
| Writer status, size, flush, hijack, push accessor and disconnect notification | Covered | `ResponseWriter` tracks status, size and commitment. It supports flush, hijack, and `Pusher()` when the underlying transport supports server push. Use request context cancellation for disconnects. [opengo writer](response_writer.go) |

## Middleware and developer tooling

| Gin capability | Status | opengo equivalent or remaining difference |
|---|---|---|
| Middleware continuation, aborts and default access logging with recovery | Covered | opengo middleware wraps `next` and can return a response or error early. `middleware.Default` installs access logging and recovery. A Gin handler chain using `Next` and `Abort` needs to be adapted to this signature. [Default preset](middleware/logger.go) |
| Origin and proxy Basic Auth | Covered | `BasicAuth` and `BasicAuthForProxy` keep origin and proxy principals distinct. Proxy challenges use `Proxy-Authenticate` and status 407. [Basic Auth](middleware/basicauth.go) |
| Client IP and request scheme | Covered | `ClientIPWithConfig` supports trusted IP peers and cloud platform headers. `TrustUnixSocket` enables Unix-listener trust. `TrustForwardedScheme` accepts trusted `X-Forwarded-Proto` and `LegacyForwardedSchemeHeaders` enables the alternative scheme headers. These options are explicit. [Proxy settings](middleware/clientip.go) |
| Request error list, metadata and filtering | Covered | Use `RecordError`, `RecordedErrors` and `middleware.ErrorLogger`. Recording is separate from rendering an HTTP error. Gin's `ErrorLoggerT` emits a JSON list into the response. opengo logs selected records via `slog`. Use `c.JSON` when a route needs to return that list. [Request errors](request_errors.go) · [Gin error logging](<C:/Users/Public/gin/logger.go>) |
| Structured logging, custom console formatting and ANSI color | Covered | Set a `slog.Logger` for structured logging, or use `LoggerConfig.Output`, `Formatter` and `Color` for console logs. Path skips and opt-in queries work with both output styles. [Logger](middleware/logger.go) |
| Per-request values and standard context | Covered | Use `SetValue`, `GetValue` and `DeleteValue` for comparable keys in the local store. `AsContext()` snapshots local values and delegates cancellation and deadlines to the request context. `c.Context()` provides the existing request context. [Local values](context_values.go) · [Context propagation](identity.go) |
| Direct context tests and parameter setup | Covered | `opengotest.NewContext` creates a recorder and direct handler context with matched route parameters. Use `AddParam` to inject or replace parameters in the fixture. [Test helper](opengotest/opengotest.go) · [Parameter injection](context.go) |
| Modes, route-print callbacks and package singleton | Covered | `Config.Mode` selects release, debug or test behavior per app. Debug mode reloads templates and reports registrations through `DebugRoute`. `ModeFromEnv` reads `OPENGO_MODE`, and [`opengos`](opengos/opengos.go) offers a lazily initialized singleton as a separate package. |

opengo also has capabilities outside this Gin checklist, including typed use-case handlers and generated OpenAPI, named-route URL building, structured envelopes and pagination, built-in health checks and shutdown hooks, metrics, tracing, and a WebSocket client and server. [opengo framework features](README.md#framework-features)

## Remaining API and behavior differences

The 42-area audit covers application capabilities. A port from Gin still
needs changes in these areas, confirmed against the same local Gin checkout.

| Area | What still differs |
| --- | --- |
| Request context and keys | Gin can pass its handler context directly as a `context.Context`. Opengo passes `c.AsContext()` when local values are needed, and `c.Context()` when they are outside the intended scope. `c.Err()` keeps reporting the handler error. [Gin context](<C:/Users/Public/gin/context.go>) · [Opengo adapter](context_values.go) |
| Panic recovery | `middleware.CustomRecovery` and `CustomRecoveryWithWriter` let opengo handlers replace the recovery response. The callback follows opengo's return-error convention, and `Recover` retains its default 500 envelope and `OnPanic` reporting hook. [Gin recovery](<C:/Users/Public/gin/recovery.go>) · [Opengo recovery](middleware/recover.go) |
| Negotiation | Both frameworks support `SetAccepted`. Opengo uses the override in preference order and otherwise continues to honor Accept quality values and specificity. [Gin negotiation](<C:/Users/Public/gin/context.go>) · [Opengo negotiation](render.go) |
| Migration and ecosystem | Route patterns, the middleware continuation model, and the defaults for decoding, redirects, and error responses differ. A Gin application also needs to verify its own `gin-contrib` packages and other integrations separately. This audit covers the framework and the modules in the local checkout. [Routing options](routing_options.go) · [Middleware](README.md#middleware-githubcomulimsopengomiddleware) |

Custom recovery, request-local values, collection lookup, and negotiation
override regression tests passed on Windows with Go 1.26.12 and Go 1.27.5,
along with the core suite, all ten opt-in module suites, benchmark fixtures,
tooling tests, and core `go vet`.

The [v0.2.0 release](https://github.com/ulims/opengo/releases/tag/v0.2.0)
passed clean installs for the core and all ten opt-in modules on Go 1.26 and
1.27. The release workflow also verified upgrades from v0.2.0 to a candidate
and rollback to v0.2.0. An upgrade between published versions can be tested
with the next coordinated release. [Release workflow run](https://github.com/ulims/opengo/actions/runs/51533123694)

## Verification

Run on 2026-12-15 with Go 1.27.5. The root and each nested integration module were tested separately.

| Check | Result |
|---|---|
| Windows opengo core and all ten integration modules | `go test -count=1 ./...` and `go vet ./...` passed in every module. |
| Linux opengo core and all ten integration modules | Regular tests passed, including `TestStartFD` and the real HTTP/3 client test. |
| Linux race detection | Core passed with `TestZeroAllocHotPaths` excluded from the race run. The allocation guard passed in the regular suite. The HTTP/3 module passed its full race run. |
| Linux JSON string fuzzing | `FuzzAppendJSONString` passed a three-second run with two workers and 12,206 executions. |
| Local Gin on Linux | Full suite passed in a writable sandbox as a non-root user. |
| Local Gin on Windows | `go vet ./...` passed. The full test suite reported four failures tied to file permission and descriptor assertions. The suite passed with those four tests excluded. |

The Windows Gin exclusions were `TestSaveUploadedFileWithPermission`, `TestSaveUploadedFileWithPermissionFailed`, `TestSaveUploadedFileToExistingDir` and `TestFileDescriptor`. These are results from this checkout and environment.

## Benchmarks

### JSON tail latency and default 404 follow-up

The 16 KiB echo profile attributed roughly 60% of opengo's allocated bytes
to the standard-library decoder growing its input buffer. Socket I/O also
accounted for a substantial share of CPU samples. Sending encoded bytes
directly to the response writer raised opengo's median p99 in paired runs.
The follow-up keeps buffered encoding and reuses its bounded scratch
buffer on the pooled request context.

The default 404 still returns the same enterprise envelope. Common errors
reuse scratch space on the pooled request context, and timestamps keep the
same UTC millisecond format using the standard library's RFC3339 fast path.

Five alternating before and after runs used the same 32-client Windows
loopback benchmark with `GOMAXPROCS=8`. The 16 KiB echo runs targeted
1.05 s each and the default 404 runs targeted 750 ms.

| Metric | opengo before | opengo after | Gin in after runs |
|---|---:|---:|---:|
| 16 KiB JSON echo p50 | 3.31 ms | 3.26 ms | 3.36 ms |
| 16 KiB JSON echo p99 | 16.98 ms | 16.43 ms | 17.02 ms |
| 16 KiB JSON echo throughput | 7,341 req/s | 7,443 req/s | 7,285 req/s |
| Default 404 throughput | 41,723 req/s | 41,567 req/s | 42,174 req/s |

The JSON p99 ranges overlapped. The updated opengo samples ranged from
15.07 to 20.01 ms and Gin's ranged from 16.13 to 20.11 ms. Default 404
loopback throughput stayed near 42,000 requests per second for both opengo
builds. In five isolated default 404 runs, opengo's median fell from
295.9 to 245.1 ns/op, with zero allocations per operation.

### Concurrent HTTP over loopback

The [HTTP benchmark](benchmarks/http_test.go) uses real HTTP/1.1 sockets,
keep-alive, 32 concurrent clients, and four pass-through middleware in each
router. Its matched workloads cover a static response, parameter lookup, a
missing route with an empty 404 response, and typed JSON binding, validation,
and rendering at two payload sizes. The JSON responses contain the same data.
Opengo also writes a newline and a content-type protection header. The
default 404 case measures the frameworks' own bodies separately. Opengo
sends a JSON envelope and Gin sends plain text.

In the 16 KiB echo profiles, Windows calls and runtime semaphore waits
accounted for over half of CPU samples in both binaries. Standard-library
JSON decoder buffer growth accounted for roughly half of allocated bytes.
The opengo changes target framework work identified on unsuccessful routes
and envelope responses. The matcher records method mismatches during the
first traversal, and the envelope appends metadata to its pooled buffer
before writing.

The table gives medians from five paired runs on Windows amd64 with Go 1.27.5,
the local Gin checkout, and `GOMAXPROCS=8`. The before and after binaries
ran in alternating order. The latency figures are medians of each run's
sampled percentiles. Allocations count the client and server together.

| Workload | opengo before, req/s | opengo after, req/s | Gin, req/s | opengo p50 / p99, ms | Gin p50 / p99, ms |
|---|---:|---:|---:|---:|---:|
| Static | 46,296 | 46,092 | 45,621 | 0.54 / 4.73 | 0.54 / 4.60 |
| Parameters | 40,900 | 41,570 | 41,822 | 0.54 / 5.00 | 0.54 / 4.99 |
| Empty 404 | 44,539 | 44,456 | 44,770 | 0.54 / 4.15 | 0.54 / 5.55 |
| 1 KiB JSON echo | 28,892 | 28,822 | 28,468 | 0.58 / 5.74 | 0.60 / 5.61 |
| 16 KiB JSON echo | 7,300 | 7,180 | 6,812 | 3.51 / 20.38 | 3.81 / 18.48 |
| Default 404 | 40,922 | 40,353 | 42,053 | 0.54 / 5.67 | 0.54 / 4.91 |

The static, parameter, and empty 404 throughput ranges overlapped between
the frameworks. The 16 KiB JSON echo used 113,068 B/op and 122 allocs/op in
opengo, and 130,902 B/op and 125 allocs/op in Gin. Opengo's median throughput
was higher for this workload and Gin's median p99 was lower.

In the shared in-process benchmarks, opengo's default 404 fell from
367.2 to 297.7 ns/op with zero allocations. Its success envelope fell from
808.0 to 727.1 ns/op. Default 404 loopback throughput stayed in the same
range across the two opengo builds.

GC traces showed that repeatedly building the request fixture distorted
some 32-worker routing microbenchmarks. Both routers now share one
prebuilt fixture. With normal GC settings and five samples, the medians
were 19.77 ns/op for opengo and 24.28 ns/op for Gin at eight workers, and
9.72 ns/op for opengo and 11.97 ns/op for Gin at 32 workers. Both reported
zero allocations.

### Static and parameter routing follow-up

In the five-parameter CPU profile, delimiter searches through
`strings.Cut` accounted for about a third of sampled CPU time. Searching
for slash bytes directly removed that overhead. The matcher now resolves
exact literal endpoints immediately, and each request context keeps one
reference to its endpoint for route metadata.

The follow-up used the same Windows host, Go version, and local Gin checkout
as the earlier routing comparison. The before binary includes the earlier
parallel routing changes. Five samples per binary targeted 400 ms each
with normal GC settings, with the binary order alternating between samples.
Serial and parallel cases ran in separate processes to reduce setup-related
GC carryover.

| Workload | opengo before | opengo after | Gin in after runs |
|---|---:|---:|---:|
| Static route | 68.83 ns | 61.31 ns | 62.18 ns |
| Route with five parameters | 167.9 ns | 139.1 ns | 158.2 ns |
| Parallel GitHub API routing, 8 workers | 21.18 ns | 19.02 ns | 25.26 ns |
| Parallel GitHub API routing, 32 workers | 11.64 ns | 10.67 ns | 13.42 ns |
| All 203 GitHub API routes per operation | 32.42 µs | 29.08 µs | 32.85 µs |
| Four pass-through middleware | 81.06 ns | 74.98 ns | 88.61 ns |

Each timing is a median. All rows reported 0 B/op and 0 allocs/op.
The static-route timings were within 1 ns of each other. The five-parameter
route took 12% less time in opengo than in Gin.

### Routing performance on December 16, 2026

CPU profiles showed that opengo spent 64% of sampled CPU time in route
matching on the eight-worker GitHub API benchmark. The matcher scanned
literal segments for delimiters, recursed down single-choice paths, and
selected a matched endpoint twice. It now compares literals at segment
boundaries, descends iteratively where possible, and returns the selected
endpoint directly.

The 32-worker samples also exposed a setup cost. The benchmark builds the
router before timing, and rebuilding a node's bucket table on every wide
branch insertion allocated enough to sometimes trigger GC during the timed
run. Each wide node now builds its bucket table once and updates it
incrementally. Under an identical allocation profiling run, allocation
volume in `addStaticChild` fell from 559 KiB to 127 KiB.

These are medians from five samples targeting 350 ms each on Windows amd64,
Go 1.27.5, and an Intel Core i9-13980HX. The before and after binaries ran in
alternating order with normal GC settings. Both used the same shared harness
and local Gin checkout. All routing rows reported 0 B/op and 0 allocs/op.

| Workload | opengo before | opengo after | Gin in after runs |
|---|---:|---:|---:|
| Parallel GitHub API routing, 1 worker | 192.5 ns | 166.4 ns | 163.2 ns |
| Parallel GitHub API routing, 8 workers | 24.16 ns | 21.11 ns | 24.22 ns |
| Parallel GitHub API routing, 32 workers | 21.76 ns | 11.47 ns | 13.15 ns |
| Static route | 88.46 ns | 69.14 ns | 62.65 ns |
| Route with five parameters | 194.0 ns | 168.5 ns | 159.7 ns |
| All 203 GitHub API routes per operation | 36.68 µs | 32.54 µs | 33.06 µs |
| Four pass-through middleware | 94.75 ns | 80.07 ns | 90.35 ns |

Parallel figures are throughput per request across workers. At 32 workers,
opengo's five samples ranged from 14.94–30.56 ns/op before the changes and
10.82–12.43 ns/op after them. Gin's samples in the after runs ranged from
12.14–22.73 ns/op.

### Previous comparison

The [comparison harness](benchmarks/bench_test.go) ran on Windows amd64 with Go 1.27.5 and an Intel Core i9-13980HX. Both opengo and Gin resolved to their local checkouts. Chi v5.5.0 is included where the harness has a Chi case. The harness's correctness test also verified that all three routers served every route in the 203-route fixture.

The native opengo and Gin benchmark suites also passed with `-bench . -benchmem -benchtime 200ms`. The table below uses only the shared harness so the workloads are comparable.

Each cell reports the median time, bytes, and allocations per operation over three runs with a 300 ms benchmark target. A dash means the harness has no corresponding case.

| Workload | opengo | Gin | Chi |
|---|---:|---:|---:|
| Static route | 84.49 ns / 0 B / 0 allocs | 61.29 ns / 0 B / 0 allocs | 343.0 ns / 368 B / 2 allocs |
| Route with five parameters | 181.6 ns / 0 B / 0 allocs | 153.1 ns / 0 B / 0 allocs | 879.6 ns / 705 B / 4 allocs |
| All 203 GitHub API routes per operation | 35.56 µs / 0 B / 0 allocs | 31.39 µs / 0 B / 0 allocs | 209.61 µs / 131,065 B / 740 allocs |
| Four pass-through middleware | 100.4 ns / 0 B / 0 allocs | 94.06 ns / 0 B / 0 allocs | — |
| Raw JSON response | 508.7 ns / 16 B / 1 alloc | 442.9 ns / 48 B / 3 allocs | — |
| opengo success envelope | 866.9 ns / 16 B / 1 alloc | — | — |
| Default 404 response | 394.3 ns / 0 B / 0 allocs | 107.7 ns / 0 B / 0 allocs | — |
| Parallel GitHub API routing per request | 33.67 ns / 0 B / 0 allocs | 12.25 ns / 0 B / 0 allocs | — |

Gin had lower median times in each shared workload. Both frameworks reported zero allocations in the routing workloads. opengo used one allocation for the raw JSON payload, and Gin used three. The default 404 cases do different work. Gin writes plain text, while opengo serializes its JSON error envelope. The parallel numbers measure throughput per operation across workers and are sensitive to scheduling. The opengo parallel samples ranged from 33.09 to 36.47 ns/op.

To reproduce the local comparison from `opengo/benchmarks` in PowerShell, with Gin checked out alongside opengo:

```powershell
$mod = Join-Path ([IO.Path]::GetTempPath()) ("opengo-bench-" + [guid]::NewGuid() + ".mod")
Copy-Item go.mod $mod
Copy-Item go.sum ([IO.Path]::ChangeExtension($mod, ".sum"))
$gin = (Resolve-Path ../../gin).Path.Replace('\', '/')
$opengo = (Resolve-Path ..).Path.Replace('\', '/')
go mod edit "-modfile=$mod" "-replace=github.com/gin-gonic/gin=$gin" "-replace=github.com/ulims/opengo=$opengo"
go test -mod=mod "-modfile=$mod" -run '^TestAllRoutersServeGithubAPI$' -bench . -benchmem -benchtime 350ms -count 5 -cpu 32 .
go test -mod=mod "-modfile=$mod" -run '^$' -bench '^BenchmarkParallelGithub_(Gin|Opengo)$' -benchmem -benchtime 350ms -count 5 -cpu 1,8,32 .
go test -mod=mod "-modfile=$mod" -run '^$' -bench '^BenchmarkHTTP' -benchmem -benchtime 550ms -count 5 -cpu 8 .
```
