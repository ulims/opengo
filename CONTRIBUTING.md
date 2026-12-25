# Contributing to opengo

Thanks for helping. A few rules keep opengo small and fast.

## Ground rules

- **Standard library only.** The `github.com/ulims/opengo` module requires no
  other modules, and CI enforces it. Integrations that need a dependency (YAML,
  OpenTelemetry, a faster JSON codec) plug in through an interface such as
  `Config.YAML`, `Config.JSON` or `middleware.Tracer`.
- **No allocations on hot paths.** Routing, the middleware chain, the success
  and error envelopes, and metrics recording allocate nothing.
  `TestZeroAllocHotPaths` guards this. Run the benchmarks before and after a
  change to a hot path and put both numbers in the pull request.
- **Compatible with net/http.** An `*App` is an `http.Handler`, and standard
  middleware and handlers must keep working.

## Before you open a pull request

```sh
bash scripts/check.sh --quick  # format, vet, tests, core module graph, clean installs
bash scripts/check.sh          # also runs JSON fuzzing and shared benchmarks
```

CI runs the quick check on Linux, macOS, and Windows with Go 1.26 and 1.27.
Linux also runs race checks for the core and the HTTP/3 integration. The
core allocation guard runs in the regular suite.

## Scheduled security checks

The security workflow runs every Tuesday at 04:17 UTC and supports manual
dispatch. It runs native fuzz targets and `govulncheck` in separate Linux jobs
using the latest available patches of Go 1.26 and 1.27. Both checks cover the
core and each opt-in module from their own module directories. The scanner is
installed at a pinned version outside the module graph.

```sh
bash scripts/security.sh fuzz
bash scripts/security.sh vuln
FUZZTIME=2s bash scripts/security.sh fuzz  # shorter local smoke run
```

Fuzz targets use two workers and run for 15 seconds each by default. Keep a
`FuzzIntegration` target in the root package of each opt-in module. The scanner
checks source using the active Go toolchain and the live Go vulnerability
database. A scanner finding or tool error fails its job after the remaining
modules are checked. Review findings using the reporting process in
[SECURITY.md](SECURITY.md). [Go fuzzing](https://go.dev/doc/security/fuzz/) ·
[Go vulnerability scanning](https://go.dev/doc/security/vuln/)

## Clean installs and benchmarks

To run just the clean installs from the repository root, use
`go -C scripts/ci run .`. The checker serves candidate module archives from
a temporary Go proxy and tests each module in a fresh consumer with
`GOWORK=off` and a fresh module cache. Each integration must resolve its
declared core version through the consumer's module graph. The checked-in
development replacements continue to support local module tests. Go consumers
ignore those replacements. [Go module replacement rules](https://go.dev/ref/mod#go-mod-file-replace)

Benchmarks compare opengo with gin and chi:

```sh
cd benchmarks && go test -run '^$' -bench . -benchmem -count 6 > new.txt
```

Use [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat) to compare
with a run from the main branch.

## Sustained load and rolling restarts

`TestProcessSoak` is an opt-in loopback test for a locally built server. It
runs 32 paced clients against static and parameter routes, 1 KiB and 16 KiB
JSON echoes, SSE, a 404, and a simulated dependency failure. It starts a
replacement process and sends it traffic before retiring the old process.
Each retirement checks readiness, stops new connections, finishes an active
SSE stream, and checks that the shutdown hook ran once after the stream.

```sh
OPENGO_SOAK_DURATION=5m OPENGO_SOAK_RESTART_INTERVAL=45s GOMAXPROCS=4 \
  go test -run '^TestProcessSoak$' -count=1 -v -timeout 7m .
```

Set `GOTOOLCHAIN` to the Go patch release being verified. For PowerShell,
set the same variables through `$env:` before running `go test`. The test
reports unexpected responses, sampled p99 latency, restarts, and sampled
heap and goroutine peaks. Use a staging run to measure deployment-specific
latency and memory limits under representative traffic.

For an opengo and Gin comparison, run the opt-in process pilot in the
benchmark module. Each framework receives the same paced route, JSON,
404, SSE, and dependency workload. The pilot starts replacement processes
before draining the old ones and exercises dependency HTTP errors,
timeouts, and disconnected sockets on a loopback-only upstream.

```sh
GOWORK=off OPENGO_PILOT_DURATION=24h GOMAXPROCS=4 \
  go -C benchmarks test -run '^TestStagingPilot$' -count=1 -v -timeout 25h .
```

The default restart interval is 45 minutes. The pilot injects a fault for
one minute every 15 minutes. Each framework records its own restart
outcomes and the first successful readiness response after each fault
window. A failure in one framework leaves the other running. Progress
logs include per-workload counts, p99 latency bounds, and process resource
samples. A separate
application staging check is needed for deployment networking and real
dependencies.

## Changes

- Add a line under **Unreleased** in `CHANGELOG.md`.
- Public API needs a doc comment, and new features need a test and, where it
  helps, a runnable `Example`.
- Breaking changes need a reason and a migration note in the changelog.

## Compatibility and rollback

Set the GitHub repository variable `OPENGO_COMPAT_BASELINE` to the coordinated
published release used for comparison in CI. The compatibility job runs on
Go 1.26 and 1.27. On a manual dispatch of **CI**, `baseline_version` overrides
the repository variable for that run. With neither value configured, CI still
runs the checker's fixture tests and skips the published comparison.

```sh
go -C scripts/ci run . -baseline v0.2.0
go -C scripts/ci run . -baseline v0.2.0 -baseline-dir /path/to/local/baseline
```

The first command resolves the core and all ten integration tags through the
configured Go proxy. The second packages a local checkout as a fixture for
testing the workflow. Each module gets a separate consumer with a fresh
module cache for the run, `GOWORK=off`, and exact module versions. The checker
runs the consumer against the baseline, upgrades it to the candidate via a
temporary module proxy, then restores its original `go.mod` and `go.sum` and
checks the resolved graph and behavior again. The consumer exercises routing,
JSON binding, response envelopes, standard HTTP middleware, and shutdown.
Each integration adds a compile-time API contract.

A pinned `apidiff` in the tooling module compares the importable packages
for each baseline and candidate module on the runner's platform. Incompatible
changes fail the gate, and the checker still runs rollback after an upgrade
or API check fails. Candidate versions are reserved for the temporary proxy.
[Go API diff](https://pkg.go.dev/golang.org/x/exp/apidiff)

## Releasing (maintainers)

Prepare a versioned changelog section and check the integration core
requirements. Dispatch [Release opengo](.github/workflows/release.yml) from
the default branch. Set `version` to the coordinated version and supply
`previous_version` if an older coordinated release is accessible. The
workflow also uses `OPENGO_COMPAT_BASELINE` as the predecessor when set.

The workflow tests candidate archives on Go 1.26 and 1.27. It then pushes
`v0.2.0` and tags such as `integrations/http3/v0.2.0` in one atomic push,
with each tag pointing to the tested commit. A rerun reuses tags already at
that commit. After the Go proxy checks pass, the workflow publishes the
GitHub release notes. [Go release workflow](https://go.dev/doc/modules/release-workflow)

Use these commands from the matching checkout to run the published checks
locally. The last command requires both coordinated releases to be available.

```sh
go -C scripts/ci run . -published -version v0.2.0
go -C scripts/ci run . -baseline v0.2.0
go -C scripts/ci run . -baseline v0.1.0 -upgrade-to v0.2.0
```

The published checks use the Go proxy configured for the runner or local
shell. A private distribution channel needs its own proxy or Git credentials.
Set `OPENGO_COMPAT_BASELINE` once the release is reachable for subsequent
candidate comparisons.
