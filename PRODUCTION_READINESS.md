# Production readiness audit

**December 16, 2026**  
Reference checkout is Gin v1.12.0 at `c46982b`.

Opengo has enough functionality and performance for a controlled evaluation.
The main blockers to a broader production rollout are shutdown ordering,
release reproducibility, and a few resource and filesystem safety boundaries.
Feature coverage and throughput are tracked in the [Gin comparison](GIN_PARITY.md).

The audit covers the core packages, bundled middleware, WebSocket support,
and the release and security checks for the ten optional modules. It uses
source inspection, a fresh test and scanner run, and isolated loopback
lifecycle probes. Hosted CI history, production incidents, sustained staging traffic,
and authenticated access to the opengo repository are outside the evidence.

## Implementation progress

- HTTP cleanup now waits for active handlers and their serve loops. The
  standard HTTP server cancels request contexts and closes tracked connections
  when the drain fails. Cleanup hooks run only after every transport in the
  lifecycle drains successfully. A fresh lifecycle resets readiness after a
  successful shutdown. Protocol-specific closure for detached connections
  remains an application responsibility. [Server lifecycle](server.go)
- The Go 1.26 JSON checks use a reference with per-byte UTF-8 repair before
  marshaling. This keeps opengo's documented literal replacement characters
  stable across toolchains. [JSON implementation](json.go#L101) ·
  [JSON compatibility checks](perf_test.go#L14)
- CI now checks the core, benchmark module, and all ten integrations on the
  Go 1.26 and 1.27 release lines. Each module also gets its own downstream
  install through a temporary proxy. The check uses a fresh module cache
  and verifies the exact core requirement and absence of effective
  replacements. The published-tag check uses the configured Go proxy.
  Public lookup of the planned `v0.2.0` artifacts returned 404 during this
  audit, so hosted release verification remains pending.
  [CI workflow](.github/workflows/ci.yml) · [Release checks](CONTRIBUTING.md#releasing-maintainers)
- Disk-backed `Static` opens a confined root for each request. The outermost
  opengo app owns spill files created by form parsing across request copies,
  adapters, mounts and redispatch. Upload saves copy to the destination
  directory and replace a regular file only after the copy completes. The
  regression tests cover failed copies, symlink boundaries, and cleanup on
  handler errors and panics. The core passed on Windows and Linux with
  Go 1.26.0 and Go 1.27.5, including the symlink fixtures on Linux. Windows
  passed all ten opt-in suites, the benchmark fixture tests and `go vet` on
  both versions. The Linux Go 1.27.5 race suite passed with the allocation
  guard exercised in the regular suite.
  [Regression tests](file_lifecycle_test.go) · [File and upload behavior](README.md#framework-features)
- Body limits now detect streamed overflow even when a decoder swallows the
  read error. Explicit limits follow request adaptations and bound downstream
  raw readers. Proxy resolution stops at unusable hops and supports requiring
  a trusted peer for platform headers. The rate limiter can cap bucket
  cardinality and reject new keys until idle buckets expire. Core and HTTP/3
  tests passed on Windows and Linux with Go 1.26.0 and Go 1.27.5, including
  loopback checks over HTTP/1.1, HTTP/2, and HTTP/3. Windows passed all ten
  opt-in suites, the benchmark fixture tests, and `go vet` on both versions.
  The Linux Go 1.27.5 race checks passed for the core and HTTP/3, with the
  allocation guard exercised in the regular suite.
  [Deployment examples](README.md#request-limits-and-proxy-deployments) ·
  [Loopback and saturation tests](middleware/request_boundary_test.go)
- Weekly and manually dispatchable Linux jobs run native fuzzing and pinned
  `govulncheck` on Go 1.26 and 1.27. Fuzz targets cover routing, form mapping,
  forwarded headers, WebSocket messages, JSON escaping and each optional
  integration. The scanner checks the core and each integration separately
  against the live Go vulnerability database. All 15 fuzz targets passed
  local Linux smoke runs with Go 1.26.0, Go 1.26.12 and Go 1.27.5. The scanner
  reported zero reachable vulnerabilities across the 11 modules on Go 1.26.12
  and Go 1.27.5. Go 1.26.0 reported reachable standard-library advisories and
  the job returned failure after scanning every module. The workflow requests
  the latest patch in each line.
  [Security workflow](.github/workflows/security.yml) ·
  [Local commands](CONTRIBUTING.md#scheduled-security-checks)
- The compatibility gate verifies a coordinated baseline, compares exported
  APIs and rehearses upgrade and rollback in separate clean consumers for the
  core and each integration. The rollback restores the original module files
  and checks the full version graph before rerunning the consumer tests. Public
  lookups for `v0.1.0`, `v0.2.0` and `@latest` returned 404 for the core. All
  ten integration tags at `v0.2.0` also returned 404. GitHub repository and
  tag lookups returned 404 with the available access. The CI gate accepts a
  resolvable version via `OPENGO_COMPAT_BASELINE` or manual dispatch.
  All eleven modules passed the local fixture rehearsal on Windows with
  Go 1.26.12 and Go 1.27.5. A separate fixture removed an exported symbol
  and verified that the gate reported the break and restored the baseline.
  [CI workflow](.github/workflows/ci.yml) ·
  [Compatibility commands](CONTRIBUTING.md#compatibility-and-rollback)
- The published compatibility check was retried on both Go lines through
  the public proxy. All eleven `v0.2.0` module downloads returned 404 on
  both. The real-release install and upgrade checks remain blocked until
  an accessible distribution channel is available.
- The `v0.2.0` release workflow tests candidate archives, pushes all eleven
  tags atomically, verifies installs and upgrades through the Go proxy on
  both supported Go lines, then publishes GitHub release notes. A disposable
  Git repository verified the tag push, rerun, and conflict paths. The local
  release preflight passed for all eleven candidate modules on Go 1.26.12
  and Go 1.27.5. Publishing remains blocked because the available workspace
  has no Git metadata and the canonical GitHub repository returned 404 with
  the available access.
  [Release workflow](.github/workflows/release.yml) ·
  [Remaining Gin differences](GIN_PARITY.md#remaining-api-and-behavior-differences)
- A five-minute Windows HTTP loopback soak passed on Go 1.26.12 and Go
  1.27.5. Each run drove 32 paced clients through six rolling process
  restarts and a final graceful shutdown. Every retirement returned 503
  on readiness, stopped new connections, completed an in-flight SSE
  stream, and ran the shutdown hook once. Each version handled 119,968
  requests at about 400 requests per second with zero unexpected results.
  Sampled p99 was 2.075 ms and 2.273 ms, respectively. Peak sampled heap
  was 3,598,544 and 2,491,528 bytes, with 20 and 23 goroutines. The runs
  shared a host and used locally built binaries and synthetic traffic.
  [Test and reproduction command](CONTRIBUTING.md#sustained-load-and-rolling-restarts)

Windows source tests and all eleven candidate installs passed on
Go 1.26.0 and Go 1.27.5. Linux Go 1.27.5 passed the same checks plus
the core and HTTP/3 race suites. The workflow passed `actionlint`.

The updated core passed on Windows and Linux with Go 1.26.0 and Go 1.27.5.
Windows also passed the ten opt-in module suites, benchmark fixture tests,
`go vet`, and short JSON fuzz runs on both toolchains. The Linux Go 1.27.5
race suite passed with the allocation guard exercised in the regular suite.

## Audit findings and acceptance criteria

The findings describe the audit baseline. See the implementation progress
above for changes that have landed since the audit.

The findings describe the audit baseline. See the implementation progress
above for resolved parts of the shutdown and toolchain work.

`P0` items gate a production pilot that uses the affected capability.
`P1` items gate a stable release and broader adoption.

| Priority | Area | Evidence and comparison | Required outcome |
| --- | --- | --- | --- |
| P0 | HTTP shutdown and readiness | A loopback probe showed cleanup hooks running while a request was still active after `ShutdownTimeout`. A second transport using the same app inherited its previous shutdown flag. Hooks run synchronously after shutdown, and the final wait for the serve function has no deadline. Gin documents application-managed `http.Server` shutdown. Opengo's integrated lifecycle owns the additional ordering guarantees. [Opengo lifecycle](server.go#L113) · [Gin graceful shutdown](<C:/Users/Public/gin/docs/doc.md>) | Define whether an app supports sequential and simultaneous transports. Enforce that contract and make admission, drain, forced close, and cleanup distinct phases. Use one documented supervisor budget, make timeout errors observable, and keep shared resources alive until active handlers exit or are explicitly cancelled and accounted for. Test graceful completion, in-flight timeout, startup failure, concurrent termination, hook order, and listener reuse. |
| P0 | Published releases and consumer builds | The contributor guide refers to CI, a release workflow, and a check script. All three are absent from this workspace. The public Go proxy returned 404 for the documented `v0.1.0`. Private repository and tag status remain unverified. Every integration uses a local core replacement for development. For example, HTTP/3 calls the unreleased `ServeTransport` API while declaring `v0.1.0`. Gin has tag-driven release automation and a versioned changelog in the reference checkout. [Contributor guide](CONTRIBUTING.md) · [HTTP/3 module](integrations/http3/go.mod) · [Gin release workflow](<C:/Users/Public/gin/.github/workflows/goreleaser.yml>) · [Go module replacement rules](https://go.dev/ref/mod#go-mod-file-replace) | Confirm the distribution channel and restore a reproducible release workflow. In a clean consumer directory with `GOWORK=off` and no local replacements, resolve and test the intended core version and each separately tagged opt-in module. Verify the declared core minimum for each integration, including HTTP/3. Record the version and commit used in the release. |
| P0 | Advertised Go version | The core builds on the advertised minimum, Go 1.26.0. Two test entries fail on Windows because the hand-written JSON fast path emits literal replacement characters while that Go version's default encoder emits Unicode escapes for invalid UTF-8. The strings decode to the same value. Both entries pass on Go 1.27.5. The reference Gin CI runs Go 1.26 and 1.27. [JSON fast path](json.go#L101) · [JSON checks](perf_test.go#L14) · [Gin test matrix](<C:/Users/Public/gin/.github/workflows/gin.yml>) | Decide which response bytes form part of opengo's compatibility contract. Keep semantic-equivalence checks for equivalent escapes where byte spelling is unspecified, and pin exact bytes where required. Test both toolchain lines and include malformed input, escaped strings, strict decoding, and error shapes. Publish the verified compatibility floor. |
| P0 for uploads or mutable static roots | Filesystem and multipart ownership | Uploads already use `os.Root`. Saving an upload truncates the destination before the copy completes. Disk-backed static serving uses `os.DirFS`, which does not confine symlink targets. Form parsing also operates on the current request, which can be a copy after middleware or redispatch. `net/http` cleans the form attached to its original request, so spill-file ownership across opengo request copies needs verification. Gin's basic disk-backed static serving uses `net/http` filesystem helpers and likewise needs an explicit boundary for writable trees. [Static files](files.go#L21) · [Upload saving](extras.go#L98) · [Multipart parsing](bind.go#L483) · [Request adaptation](context.go#L121) · [Gin static helpers](<C:/Users/Public/gin/routergroup.go>) · [Go filesystem confinement](https://go.dev/blog/osroot) | Offer a confined disk-backed static option using `os.Root`, with a documented handle lifetime and migration guidance for intentional symlinks. Define one owner for multipart cleanup across wrappers, mounts, redispatch, and failure. Offer atomic upload publication with explicit overwrite semantics while preserving the existing helper's contract through migration. Verify cleanup, symlink boundaries, partial-write behavior, cancellation, and Windows and Linux differences using isolated fixtures. |
| P0 for public streaming or upgraded traffic | Long-lived connections | Opengo owns WebSockets, SSE, inherited listeners, and an HTTP/3 adapter beyond the Gin core comparison. `http.Server.Shutdown` does not drain hijacked WebSockets. The core `Serve` path does not register protocol-specific drain handling. [Server](server.go#L113) · [WebSocket upgrade](websocket/upgrade.go) · [HTTP/3 integration](integrations/http3/http3.go) · [Go shutdown contract](https://pkg.go.dev/net/http#Server.Shutdown) | Define a shutdown handshake for framework-managed upgrades, a hard close at the deadline, and an extension point for application-owned connections. Verify SSE completion and flush errors, HTTP/2 and HTTP/3 draining, inherited listeners, client cancellation, and connection or goroutine cleanup after repeated shutdowns. |
| P1 | Proxy boundaries, request budgets, and admission control | Opengo's trusted-peer forwarding middleware is explicit. Its opt-in platform header is trusted unconditionally as documented. Gin's `New` initially trusts all proxy ranges and its server helpers warn about that default. Opengo's body cap protects framework binders, and body-limit middleware also bounds raw readers. The per-instance rate limiter lazily evicts idle keys and has no bucket limit. [Proxy middleware](middleware/clientip.go) · [Body limit](middleware/bodylimit.go) · [Rate limiter](middleware/ratelimit.go#L96) · [Gin proxy defaults](<C:/Users/Public/gin/gin.go>) | Provide deployment examples for direct clients, a trusted proxy chain, and isolated platform edges. Offer bounded limiter state with a documented saturation policy. Make the request quota boundary explicit for adapters and mounted handlers. Verify consistent 413 responses for declared and streamed bodies, constrained bucket cardinality, and forwarding behavior across HTTP protocols. Promote these checks to pilot gates where the feature controls public admission. |
| P1 | Recovery, diagnostics, and security assurance | Both frameworks offer recovery middleware. Opengo's HTTP adapter restores request and writer state on normal return, and its recovery layer handles panics independently. Recovery and 5xx logs include application-supplied panic and error values, which can contain secrets. The workspace has a disclosure policy and one checked-in fuzz target. Gin's reference workflow covers two Go release lines, multiple OSes and build settings, race checks, CodeQL, and a scheduled security scan. [Opengo recovery](middleware/recover.go) · [HTTP adapter and error logging](app.go#L427) · [Security policy](SECURITY.md) · [Existing fuzz target](perf_test.go#L30) · [Gin CI](<C:/Users/Public/gin/.github/workflows/gin.yml>) · [Gin CodeQL](<C:/Users/Public/gin/.github/workflows/codeql.yml>) | Verify request and writer restoration during panics, including committed responses and wrapped handlers. Add parser and protocol fuzzing and keep regression seeds. Make log redaction and diagnostic endpoint access part of the deployment contract, with tests for synthetic secrets. Run pinned static tools and vulnerability checks in CI, with a documented triage owner and an advisory and patch drill. |
| P1 | API and behavioral compatibility | Opengo's current policy allows breaking minor releases before v1. Gin has a v1 module and a historical changelog. Opengo intentionally differs on several defaults, including trailing slashes, HEAD and OPTIONS, method mismatch responses, strict JSON, and its error envelope. A successful build does not exercise these contracts. [Opengo changelog](CHANGELOG.md) · [Gin changelog](<C:/Users/Public/gin/CHANGELOG.md>) · [Behavior matrix](GIN_PARITY.md) · [Go module versioning](https://go.dev/doc/modules/version-numbers) | Establish a released baseline and an API compatibility check for the core and each integration. Compile and exercise representative consumers across the supported upgrade window. Add behavioral contract fixtures for routes, binding, envelopes, headers, middleware, and `net/http` interop. Define what may change in a patch, a deprecation window, and the migration and rollback procedure before v1. |

## Delivery order

1. **Make releases verifiable.** Restore test commands and CI from an actual Git checkout. Resolve the Go 1.26 JSON contract before tagging. Add a clean-consumer job, a no-third-party core check using both the module graph and dependency listing, and separate jobs for every opt-in module. Keep the published version and integration constraints consistent. This gives later changes a baseline for API comparisons. [Go release workflow](https://go.dev/doc/modules/release-workflow)
2. **Close lifecycle and storage risks.** Land lifecycle changes in the existing server APIs or through additive configuration with explicit migration where behavior changes. Establish runtime checks for pending requests, upgrades, new admissions, and cleanup. Implement the filesystem and multipart work before enrolling public uploads or writable asset roots.
3. **Build ongoing security and reliability checks.** Run regular suites on Linux, Windows, and macOS for the advertised minimum and current supported Go lines, plus race checks on supported builders. Keep allocation assertions in ordinary runs. Add scheduled fuzz runs for routing and escapes, binders, forwarding, and WebSocket frames. Track scanner results for the core and each optional module in the configurations released. Use patched Go toolchains for production builds. Define a soak workload with mixed requests, streams, dependency failures, and restarts. Set memory, connection, error-rate, and latency thresholds from a staging baseline before gating a release. [Go security tools](https://go.dev/doc/security/) · [Go release support policy](https://go.dev/doc/devel/release#policy)
4. **Prove the upgrade path before v1.** Run API comparisons with a pinned CI-only tool such as `apidiff`. Use an external consumer with versioned imports, smoke-test upgrades from the previous supported release, and rehearse canary and rollback with the same configurations. Preserve the JSON envelope and documented behavior. Give any required hardening changes a versioned migration note. [Go API diff tool](https://pkg.go.dev/golang.org/x/exp/cmd/apidiff)

For the dependency update, start with `x/net` and `x/text` in HTTP/3 and
review the `x/crypto` and `x/text` pins in the validator module. Validate
the minimum Go version selected by the patched module graph and rerun the
optional transport and binding suites before tagging them.
[Go advisory GO-2026-7051](https://pkg.go.dev/vuln/GO-2026-7051) ·
[Go advisory GO-2026-5970](https://pkg.go.dev/vuln/GO-2026-5970)

The core continues to require only the Go standard library. Release tools,
scanners, compatibility fixtures, and protocol conformance tools run in CI
or a separate tooling module. Codecs and HTTP/3 remain separately versioned
opt-in modules.

## Fresh verification

| Check | Result |
| --- | --- |
| Windows core on Go 1.27.5 | `go test -count=1 ./...` and `go vet ./...` passed. `go list -m all` listed only opengo. |
| Windows core on Go 1.26.0 | Compilation succeeded. `TestAppendJSONStringMatchesEncodingJSON` and one seed of `FuzzAppendJSONString` failed on the invalid UTF-8 byte representation. |
| Linux core on Go 1.27.5 | Regular tests and the race suite passed. The allocation guard ran in the regular suite. |
| Isolated lifecycle checks | The cleanup hook ran before the active loopback request completed after the shutdown deadline. A separate sequential call recorded the stale app shutdown flag. The probes ran in a scratch module. |
| Vulnerability scan on Windows, default build settings | `govulncheck` reported zero reachable known vulnerabilities in the opengo core, its ten opt-in modules, and the local Gin checkout. HTTP/3 also reported 3 findings at imported-package level and 27 additional findings at required-module level. The validation integration reported 6 at required-module level. Gin reported 2 package-level findings and 1 at module level. Review and update the affected opt-in dependencies before publishing, then rescan the shipped platforms and configurations. [Go vulnerability scanning](https://go.dev/doc/security/vuln/) |
| External release lookup | The public Go proxy returned 404 for `github.com/ulims/opengo@v0.1.0`. Consumer tests against a published baseline depend on verifying the intended public or private distribution channel. |
