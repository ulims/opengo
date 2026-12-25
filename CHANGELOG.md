# Changelog

All notable changes to opengo are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/). Until v1.0.0, minor versions may
contain breaking changes; each one is listed under **Changed** with what to do.

## [Unreleased]

## [1.1.0]

### Added

- Optional i18n integration for v1.1.0 with profile and header negotiation,
  regional fallback, plural templates, localized API and validation messages,
  HTTP and RPC locale propagation, and an extraction and coverage CLI.
  See the [integration guide](https://github.com/ulims/opengo/tree/v1.1.0/integrations/i18n).
  The core has no new dependencies.
- Install the integration with `go get github.com/ulims/opengo/integrations/i18n@v1.1.0`.
  Applications can keep using core v1.0.0 or upgrade to v1.1.0.

## [1.0.0]

### Changed

- Establish a checked public API baseline for the core packages.
- During plain HTTP/1 shutdown, close pending connections that have yet
  to send their first request. Active requests continue to drain.
- Keep the v0.2.0 minimum core requirement for the optional integrations.
  Install core v1.0.0 explicitly alongside an integration to select it.

### Added

- Route isolation fuzzing, static filesystem regression tests, retained
  heap checks and native HTTP comparisons across five frameworks.

## [0.2.0]

### Added

- Custom panic recovery handlers and per-middleware diagnostic writers.
- Comparable request-local keys and an `AsContext` adapter that snapshots
  local values and carries the request's cancellation and deadlines.
- Presence-aware form and query collection helpers and a request-local
  `SetAccepted` override for content negotiation.

- A release workflow verifies the core and all ten opt-in modules on Go 1.26
  and 1.27, publishes coordinated tags, and verifies published installs and
  upgrades before announcing the release.
- An opt-in process soak test drives mixed loopback traffic through rolling
  restarts and checks readiness, in-flight streams, and shutdown hooks.
- An opt-in CI gate compares public APIs with a published baseline and tests
  upgrades and rollback in clean consumers on Go 1.26 and 1.27.
- Scheduled and manually dispatchable fuzzing and vulnerability scans for
  the core and all ten opt-in modules on Go 1.26 and 1.27.
- `RateLimitConfig.MaxKeys` bounds per-instance limiter state, and
  `ClientIPConfig.RequireTrustedPlatformPeer` checks the direct peer before
  accepting a platform client IP header.
- Restored CI across Go 1.26 and 1.27, including clean-consumer installs for
  the core and all ten opt-in modules. The integration minimum now targets
  core v0.2.0, the release that includes the APIs used by these modules.
- Advanced form and query mapping through `BindForm`, `MapFormWithTag` and
  `Config.AdvancedFormMapping`. Added `UnmarshalParam` and per-field parser selection.
- Opt-in Sonic, jsoniter and go-json codecs, dynamic XML maps, response push
  access and direct context parameter injection.
- Unix-socket proxy trust and legacy scheme-header options, configurable
  console formatters and colors, per-app modes, debug route hooks, and an
  opt-in singleton package.
- Binding tag defaults, fixed arrays, explicit collection formats and date
  formats, query and form lookup helpers, and per-call custom binders through
  `BindWith`. OpenAPI describes typed defaults and fixed-size parameters.
- Built-in validation of struct elements in top-level slices and arrays,
  with indexed error paths.
- An optional go-playground validator module for cross-field, collection and
  struct-level rules, including existing Gin `binding` tags.
- Media codec registration for request binding and content negotiation, plain
  text binding, and separate opt-in YAML, TOML, Protobuf, BSON and MessagePack modules.
- Per-response rendering, JSON formatting and JSONP, PDF responses, streaming
  with a known content length, and opt-in HTML template reload and delimiters.
- Prefixed route parameters, a `QUERY` helper, bounded internal redispatch,
  escaped-path controls, and opt-in canonical redirects and 404 method fallback.
- Inherited listeners via `StartFD` and an opt-in HTTP/3 module that uses
  the app's graceful shutdown lifecycle.
- Typed request error recording and logging, proxy Basic Auth, and trusted
  forwarded scheme handling.
- Single-file FS routes, opt-in directory listings, and directory mode
  settings for confined uploads.
- Direct handler test contexts, handler and middleware introspection, a
  logger and recovery preset, request-store helpers, callback streaming,
  and opt-in `json.Number` decoding.

### Changed

- Reduced routing work on successful requests by matching literal segments
  directly, walking unambiguous branches iteratively, and selecting the
  endpoint once. Wide routing nodes build their child bucket table once
  and update it as routes are added.
- Exact literal routes resolve eligible endpoints immediately. Parameter
  matching uses byte searches for separators, and the request context
  keeps a single reference to its matched endpoint.
- Route misses distinguish unknown paths from unsupported methods in one
  trie traversal. Success and error envelopes append their metadata directly
  to the pooled JSON buffer.
- JSON responses and common error envelopes reuse bounded scratch space on
  the pooled request context.

### Fixed

- Body-limit overflows in framework readers and downstream adapters now
  produce the standard 413 response while the response is uncommitted.
- Trusted forwarding walks preserve hop boundaries across repeated headers
  and quoted `Forwarded` fields. A present but unusable configured header
  now stops fallback to lower-priority headers. Place alternate headers later
  in the list for deployments where higher-priority headers are absent.
- Confined `Static` lookups to their configured directory, including index
  files. Multipart spill files are removed after request handling, including
  across request copies and mounted apps. Upload saves publish by rename after
  copying so a failed copy leaves any existing destination intact.
- Cached body and form read failures remain visible across binding attempts.
- Shutdown hooks wait for all active transports and handlers to drain.
  Timed-out HTTP requests are cancelled and cleanup hooks are skipped when
  drain fails. A successful shutdown allows a fresh serving lifecycle.
- The JSON string tests now pass on both Go 1.26 and Go 1.27 with the
  existing wire representation for invalid UTF-8.

## [0.1.0] - 2026-12-15

First public release.

### Added

- **Core:** `App`, groups, `HandlerFunc func(*Context) error`, a zero-allocation
  segment-trie router (`{param}`, `{rest...}`, custom methods, `NoRoute`,
  `NoMethod`, raw and cleaned paths), `Mount` for any `http.Handler`, and
  net/http middleware through `UseHTTP` / `FromHTTP`.
- **Routing before middleware:** app-wide middleware sees `c.Route()`,
  `c.RoutePattern()` and path parameters, as in gin. A middleware that changes
  the request method is re-routed.
- **Envelope:** one JSON envelope for every response, hand-encoded and checked
  byte for byte against `encoding/json`; framework errors carry a pre-encoded
  head.
- **Errors:** `*Error` with codes, field errors and guidance; `ErrorMapper` for
  domain errors; RFC-style 404/405/406/413/415/504 handling.
- **Handlers:** typed `Handle`, `HandleNoInput`, `HandleCommand`, `HandleCtx`;
  `BindAs[T]`; pagination helpers (`Page[T]`).
- **Binding:** JSON, XML, YAML (pluggable codec), forms and multipart, plus
  `param` / `uri`, `query`, `header` and `form` tags, with validation.
  `SetBodyLimit` per request.
- **Rendering:** `JSON`, `XML`, `YAML`, `HTML` templates (files, globs,
  `embed.FS`), `String`, `Blob`, `Stream`, files, and content negotiation with
  q-values (`Negotiate`, `NegotiateFormat`).
- **Per-route settings:** `Timeout`, `BodyLimit`, `Use`, `Meta` / `Value`,
  `Errors`, `Deprecated`, `Name` with `app.URL`.
- **Context values:** `SetContextValue` / `ContextValue`, a deferred
  `context.WithValue` that avoids copying the request.
- **OpenAPI 3.1** generated from routes and typed handlers.
- **Middleware:** RequestID, Logger (slog), Recover, Secure, CORS, Timing,
  Timeout, BodyLimit, Auth with roles, Gzip, RateLimit, BasicAuth, ClientIP
  with trusted proxies and platform headers, ETag, CSRF, CrossOrigin and W3C
  Trace Context (`Trace`) with a `Tracer` hook.
- **Packages:** `metrics` (Prometheus text format), `websocket` (RFC 6455
  server and client), `pprof`, and `opengotest` (test client).
- **Server:** graceful shutdown, TLS, h2c, unix sockets, health endpoints.

[Unreleased]: https://github.com/ulims/opengo/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/ulims/opengo/releases/tag/v1.1.0
[1.0.0]: https://github.com/ulims/opengo/releases/tag/v1.0.0
[0.2.0]: https://github.com/ulims/opengo/releases/tag/v0.2.0
[0.1.0]: https://github.com/ulims/opengo/releases/tag/v0.1.0
