# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

@AGENTS.md

The programmatic mcp-usage contract lives in AGENTS.md and is imported here rather than duplicated.

`mcpcli` is a Go module whose command is `mcp` (binary at `cmd/mcp`), an MCP client and inspector built on the official `github.com/modelcontextprotocol/go-sdk` (pinned at v1.8.0). The design spec (`docs/superpowers/specs/2026-10-05-mcpcli-design.md`) and the completed v1 task plan (`docs/IMPLEMENTATION_PLAN.md`) are local-only: they are gitignored along with `docs/upstream/`. The README is the user-facing contract for flags, output and exit codes, so update it whenever behavior changes. Contributions are AI-assisted and follow a fixed workflow — read `CONTRIBUTING.md` before making any change.

## Commands

Requires Go ≥ 1.27.1.

```
go build ./...
go run ./cmd/mcp --url https://example.com/mcp info
go vet ./...
go test ./...
go test ./internal/cli/ -run TestToolsCallE2E -count=1     # single test
go test ./internal/cli/ -skip TestCompatUnreachable        # fast iteration
golangci-lint run                                          # no repo config; default linters
```

`TestCompatUnreachable` takes about 3.5 minutes because its 7 connects each wait out the 30s default `--timeout`, so skip it while iterating and run the full suite before committing. The lint baseline is not clean: `golangci-lint run` (no repo config, default linters) reports ~27 pre-existing findings (26 errcheck + a staticcheck SA1019 on the deprecated `ServerCapabilities.Logging`) — do not block on them or fix them wholesale, but do not add new ones. `.github/workflows/` holds: `ci.yml` (vet + tests on PRs and main), `mcp-e2e.yml` (reusable MCP-server e2e + weekly + a per-merge repo-built self-test job `e2e-main` on main pushes; its steps are inlined per job, not shared via local composite actions — `./` action refs in a reusable workflow resolve against the caller's workspace), `release.yml` (monthly/CVE patch rollups), and `release-build.yml` (builds+attests+uploads release binaries on release; sync-homebrew-tap opens+merges the homebrew-tap bump PR).

**Releases:** publishing a GitHub release runs `.github/workflows/release-build.yml`: one Linux job cross-compiles the six `mcp-<os>-<arch>` binaries (`CGO_ENABLED=0 -trimpath`, Go from `go.mod`), attests them with `actions/attest` (GitHub artifact attestations; OIDC subject auto-derived from the repo), and uploads them to the release. Consumers verify with `gh attestation verify <binary> --repo ConsulTent/mcpcli`. `workflow_dispatch` runs the same job as a build+attest dress rehearsal (pass `-f tag=<release tag>` — the input is required; the sync job then no-ops if the tap is already current; no upload; build-only under act, which cannot mint OIDC tokens). All actions are pinned to full-length commit SHAs with `# vX.Y.Z` comments — bump SHA and comment together. The binary's version comes from `internal/version`: the `Version` constant is the baseline, and `version.Current()` prefers the module stamp from `debug.ReadBuildInfo()` (release tags win) — there are no ldflags. Every substantive change bumps the minor version; see the Versioning section of `CONTRIBUTING.md`.

## Architecture

The flow runs `cmd/mcp/main.go` → `internal/cli` (cobra tree) → `runWithConnection` (`internal/cli/run.go`) → auth provider `Build` → `connection.Open` → the command's `fn(ctx, session)`, which calls one SDK `ClientSession` method and hands the result to `internal/format`.

- **Global flags** are bound into one `GlobalFlags` struct that is stored on the root command's context. Subcommands get it with `FlagsFrom(cmd)`. `PersistentPreRunE` validates `--auth` against the registry, rejects `-i` combined with a subcommand, and sets the output mode.
- **`runWithConnection`** is the one path to a server. It enforces exactly one of `--command`/`--url` before any network access. One `--timeout` window covers the OAuth wait, the connect and `fn`. Errors propagate unchanged, and any error becomes exit 1. The `bws` and `tus` verb groups bypass it — they are not MCP connections (`auth logout` never connects either).
- **Commands that call `connection.Open` directly:**
  - `compat` opens its own pinned probe sessions that authenticate with the standard `--auth` flags (unauthenticated only under `--auth none`).
  - `jev check` opens one auth-honoring session and carves per-probe `--timeout` windows from the command context (the battery's state machine — statuses `ok|escalate|skipped|auth_skipped|error`, summary counts that always sum to the row count, doc-before-exit — is pinned in `internal/cli/jev_test.go`).
  - `auth login` forces the `oauth` provider and pings.
  - `auth logout` is strictly offline and never connects.
- **REPL (`-i`)** runs inside `runWithConnection`, but it uses `context.WithoutCancel` so the session can outlive the connect window. Each REPL line gets its own `--timeout` window.
- **`internal/connection`** builds the transport and the client. stdio uses `shellquote.Split` and `mcp.CommandTransport`, and a failed connect is wrapped with the child's captured stderr (bounded at 4 KiB). HTTP uses `mcp.StreamableClientTransport` with the auth handler. stdio rejects any auth handler.
- **`internal/trace`** powers `--trace`/`--verbose`: a nil-safe `*Tracer` (nil-receiver methods — every hook site calls unconditionally) registered as client sending middleware inside `connection.Open` (before Connect; one labeled section per Open, so compat probes get their own). Call rows are `{method, rtt, req_bytes, resp_bytes, err}` — notifications skipped; `boot` is the handshake row. Render/emit take `io.Writer` (runWithConnection passes `cmd.ErrOrStderr()`); stdout is never touched, and in `--json` mode the trace is one JSON doc on stderr. Internal time = (open+op phases) − Σ rtt. Under trace the connect spinner is skipped (the report carries the numbers once).
- **Protocol versions:**
  - `KnownVersions` in `versions.go` mirrors the SDK's `mcp.SupportedProtocolVersions()`. Update it and the README together when bumping go-sdk.
  - A known date resolves to itself even when the SDK can't speak it. `compat` depends on that to report "not-speakeable".
  - `draft` means the newest version the SDK supports.

### Auth is a registry, not a mode switch

`internal/auth/provider.go` holds the `Provider` interface (`Name`, `Build`) and the registry. The CLI must never switch on auth mode names. Validation, error messages and dispatch all come from the registry.

- To add a provider, write one new file that implements `Provider`, then register it in `RegisterBuiltins` (called from `cli`'s `init`).
- If `Build` returns `(nil, nil, nil)`, the transport sends no Authorization header.
- The SDK contract is: `TokenSource` sets the header, and on a 401/403 the SDK calls `Authorize` and retries once.
- OAuth must never launch a browser. It either prints the URL and waits on a `127.0.0.1` loopback receiver, or uses `--auth-flow manual` to read a pasted code from stdin.
- Tokens are cached in `TokenDir/tokens.json`, keyed by SHA-256 of the target string.

### Jev is an adapter slice, not a registry

`internal/jev` maps one canonical question model (TypeSafe primitives: `OpKindNoul/Choice/Score` + `Verify/Screen/Gate`) onto the known Jev MCP servers — they share no tool naming, and `jev_gate` means different things on different flavors, so ops map by semantics. `var flavors = []Adapter{jkudish{}, jevUse{}, legostin{}}` + `AdapterFor(tools)` (first Detect hit wins; auth needs runtime lookup by name, jev does not — that is why there is no Register here).

The native typesafe flavor (`jev.Typesafe`) is the exception to that slice: its `Detect` can never match an inventory (TypeSafe publishes no MCP server), so it never joins `flavors` and is selected instead by `--url` host — `*.typesafe.ai` via `IsTypesafeTarget`. Its thin wire client joins the tus/bws thin-stdlib-client family (the plain-http gate at the only `Do` site, redirects never followed via `ErrUseLastResponse`, bounded diagnostics), and `runJevDetected` + `invokeFunc` is the shared seam — `sessionInvoke` for MCP, `TypesafeClient.SystemOne` for native — so the mapping and rendering chain runs unchanged over either wire.

- To add a flavor, write one new file implementing `Adapter` (`Name`, `Detect`, `Vocabulary`, `Supports`, `Build`, `Parse`, `Probes`) and add it to the slice; no CLI change.
- `Parse` is the single type-enforcement point for untrusted tool-result JSON: per-op `Answer` typing, required-shape checks, `StructuredContent`-else-text precedence. A nil or wrong-typed answer is a parse error, never a downstream panic.
- `IsAuthError` matches provider rejections by text (token-bounded 401/402/403, "invalid api key", payment/billing); its pattern list is deliberately separate from `connection`'s connect-time heuristic — cross-referenced by comment, not shared.
- The canonical `--json` document (`{flavor, tool, verdicts, escalated?}`) is the merge contract: one shape for every flavor; raw per-flavor output stays reachable via `tools call`.

### Secret resolution is a per-run seam, not a registry

`internal/secret` defines the extensibility seam: a `Source` (`Scheme`, `Resolve(ctx, ref)`) owns one URL scheme and its ref grammar; a per-run `Resolver` built by `secret.New` (schemes lowercased at insert, duplicate schemes fail construction) dispatches `<scheme>://` values to the matching source and passes everything else through unchanged. `Expand` is single-pass — a decrypted value that is itself a registered ref is never re-scanned — and `Recognizes` is the pure, network-free classification the argv-secret warning suppression uses.

- To add a secret manager, write one new package implementing `Source` and add one registration line in `newSecretResolver` (internal/cli). Nothing else changes; unknown schemes stay literal by design.
- `bws://` refs expand in exactly two places: the resolved `--client-secret` (every run — the HTTP bearer consumes it) and `--env` values, and the latter only when the run spawns a stdio child (`--command`), so HTTP runs never pay an identity exchange for a dead env map. `expandSecretRefs` (internal/cli/secrets.go) is the one helper — called by `runWithConnection`, `runJevCheck`'s session open, compat's RunE, and `newAuthLoginCommand` (with a nil `--env` slice) — resolving before any connection opens so auth never sees a ref, writing the expanded secret back onto the flags, rejecting NUL-bearing values, and returning the map that feeds `connection.Options.Env`. The stdio transport merges that map into the child's environment append-style (exec's `dedupEnv` is last-wins, so injected keys override inherited ones). Refs resolve once per run/session: a rotated secret needs a restart.

### `internal/bws` — thin Bitwarden Secrets Manager client, stdlib crypto only

The first `Source` (`bws://`, implemented by `Source` over a lazy per-run `Client`). Pure Go because the official SDK is CGO and would break the `CGO_ENABLED=0` cross-compile; it speaks the committed wire contract directly, over caller-supplied bases (dedicated `api.<host>` and path-prefixed `vault.<host>/api` are equally valid — `NormalizeURL` canonicalizes both):

- Machine-account access-token anatomy: `0.<api-key-id>.<client-secret>:<b64 16-byte seed>` (`ParseAccessToken`). The seed never leaves the process; HKDF-SHA256 (extract key `"bitwarden-accesstoken"`, expand info `"sm-access-token"`, 64 bytes split enc/mac) derives the keys that decrypt the exchange response.
- The raw token is not a bearer. `Exchange` POSTs `{identity}/connect/token` form-encoded (`grant_type=client_credentials`, `scope=api.secrets`) into the envelope `{access_token, encrypted_payload}` — the explicit snake tags are load-bearing (underscores defeat encoding/json's case-insensitive fallback). The JWT is per-run, never cached; `encrypted_payload` decrypts to `{"encryptionKey": "<b64 64-byte org key>"}`. Redirects are never followed (`ErrUseLastResponse` — no credential re-POST, no https→http downgrade).
- EncString anatomy: `2.<iv>|<ct>|<mac>` (base64 parts) = AES-256-CBC with HMAC-SHA256 over iv‖ct, verify-then-decrypt (constant-time MAC check before any CBC work; guarded PKCS#7 strip). Encryption uses a fresh, error-checked `crypto/rand` IV.
- Endpoints: `GET /secrets/{id}`; `GET /organizations/{orgID}/secrets` — envelope key `secrets`, per-item lowercase `read`/`write` json tags, per-item `projects` objects `{id, name(EncString)}`, and a non-empty `continuationToken` fails loud (pagination unsupported); `PUT /secrets/{id}` body `{id, organizationId, key, value, note, projectIds, valueChanged}` with key/value/note encrypted as org-key EncStrings (`SecretUpdateRequest` has a client API but no CLI verb yet). `GetSecretByRef` is the shared uuid-or-name leaf both `bws get` and `Source.Resolve` call; name refs need the stored OrgID (list, decrypt keys, exactly-one match).
- Credential cache `TokenDir/bws.json` (internal/bws/credential.go): `map[sha256(normalized APIURL)]Credential` read/written through the shared `auth.ReadCacheFile`/`auth.WriteCacheFile` primitives (the same atomic 0600 discipline as tokens.json), serialized by `credentialMu`. `ResolveCredential` consults in order `--api-url` flag > `MCPCLI_BWS_API_URL` > the single cached login, failing closed with the cached instances named. Only the machine-account token is cached — never the JWT or org key.
- The `mcp bws` group (internal/cli/bws.go) bypasses `runWithConnection`: each verb carves its own `--timeout` window (the auth-login pattern), declares no parent `PersistentPreRunE` (cobra runs only the closest hook — the root's must keep firing), and `bws get` prints secret values to stdout by design, aborting on the first failing ref after the refs already resolved have printed.

### `internal/tus` — thin tus client, stdlib HTTP only

The tus 1.0.0 client (creation, HEAD, PATCH, termination) behind `mcp tus` — the `internal/bws` thin-stdlib-client template applied to a second protocol: no new dependencies (the only import beyond stdlib is the go-sdk `auth` package already in go.mod), sentinel errors matched with `errors.Is` (`ErrUnauthorized`/`ErrMismatchedOffset`/`ErrNotFound`/`ErrSizeExceeded`, each with a named consumer), byte-stable wrapper messages for goldens, bounded diagnostics (`maxDiagBytes` body echo, `maxEchoChars` server strings), and redirects never followed (`http.ErrUseLastResponse` — no credential re-POST, no https→http downgrade).

- Auth rides the registry: the client holds an `sdkauth.OAuthHandler` and honors the SDK transport contract — a nil handler (`--auth none`) sends nothing; the bearer comes from `TokenSource` per request; a 401/403 drives `Authorize` plus exactly one retry via the request factory (PATCH bodies are re-readable — no Seek hacks); an `Authorize` error propagates wrapped with zero retries (the handler owns and closes the response body). An `invalid_grant` `TokenSource` error proceeds headerless so the 401 drives `Authorize` (the go-sdk streamable token-injection mirror — the refresh path stays reachable).
- `Upload` (upload.go) orchestrates: Create or HEAD-resume, then chunked PATCHes whose offset always advances from the response's `Upload-Offset`. Any PATCH failure triggers a HEAD resync (a tusd 409 carries no Upload-Offset — HEAD is the only recovery primitive) and the resynced offset classifies: complete / advance-and-consume-one-retry / permanent 4xx abort / retry. A canceled or expired context aborts wrapping the context error with zero HEADs; a resync 404 aborts "no longer in staging" — never fake success, never re-Create (duplicate-upload guard). URL+offset context is added at exactly ONE site — the CLI failure line — so tus errors stay low-context.
- `NormalizeEndpoint` mirrors `bws.NormalizeURL` with ONE deliberate divergence (commented at the site): a non-empty path gains a trailing slash — tus endpoints are directory-style bases, and a slashless `/files` gets ServeMux-301'd into a bare redirect status error.
- The `mcp tus` group (internal/cli/tus.go) bypasses `runWithConnection` like `bws`: each verb carves its own `--timeout` window, the group declares no `PersistentPreRunE` (the root's hook keeps firing — `--auth` validation, the argv-secret warning, the `--insecure` warning), `--api-url` is the group-persistent flag (the global `--url` stays MCP-only), and step lines are success-path only — buffered and flushed after `Upload` returns, so stdout stays empty and stderr stays step-free on a failed run.
- `--insecure` threading (one recipe per package, `http.DefaultTransport.Clone()` + `InsecureSkipVerify`, preserving proxy env and HTTP/2): the root hook warns every mode and rejects `--auth basic` + `--insecure`; `connection.Open` sets the streamable transport's `HTTPClient` AND injects `oauth2.HTTPClient` into the connect ctx (client-credentials discovery reads the ctx client — `fetchPRM` adopts its Transport while keeping the no-redirect guard, and `GetAuthServerMetadata` is called with the ctx client); the tus verbs pass `g.Insecure` to `tus.NewClient` and inject the ctx client for their own auth handler's discovery; every `bws.NewClient` call site takes the flag as a parameter (login/list/get + `bws.Source.Resolve`).
- Plain-http credential gate (v1.6.1): a credential never travels plain http — three wire-boundary gates sharing `auth.IsLoopbackHost`: the root hook's `--url` predicate (parse-fail/empty host fails closed; loopback + `--insecure` = warn-and-proceed; otherwise exit 1 pre-connect), the tus client's `send()` (the only `Do` site — covers `--api-url`, resume/positional URLs, and Location-derived URLs, closing `tusSameHostGuard`'s host-only hole), and the bws client's `Exchange`/`apiCall` (naming the firing base). Gate errors are plain strings, byte-pinned by goldens — no sentinels (zero `errors.Is` consumers; the tus retry classifier treats them as non-permanent by non-match).

### Output contract

- Results go to stdout. Decoration (steps, spinners, status lines) goes to stderr.
- `ui.Current` is a package global (`Rich`/`Plain`/`JSON`) set once per run.
- `--json`: each command emits one `format.EmitJSON` document of the SDK result struct, and the ui layer writes nothing.
- `--plain`: output must contain zero non-ASCII and zero ANSI-escape bytes. Tests assert this.
- Image/audio content blocks render as one ASCII summary line each (`[image/png content, N bytes]`); `--outfile` (tools call, resources read, REPL call/read) writes image/audio blocks and resource blobs to files with MIME-derived extensions and prints `wrote` notices to stderr in every mode.
- `--in-file` internals (`internal/cli/infile.go`; surfaces on jev ask/screen/verify, tools call, prompts get — the usage rules live in AGENTS.md, imported above): a parse/apply split — `parseInFiles` produces specs (bare PATH or `KEY=PATH`, split on the first `=` like `--arg`; `validKeys`/`allowBare` enforced at parse), `applyInFiles` reads each one through `readInputBounded` (`os.Open` + `f.Stat`, regular files over the 8 MiB cap rejected by size first, the read wrapped in `io.LimitReader(cap+1)`) and returns primary + keyed values, keeping duplicate-key handling at the callers' merge points. Values are raw strings by construction, never JSON-decoded. UTF-8 is validated with the first invalid byte's offset named (`utf8InvalidOffset`); stdin (`-`) is once per invocation via the shared `stdinRead` flag (`errStdinUsedTwice`, checked in both `readArgsInput` and `readInputBounded`); reads fail fast pre-connect and print `read <path> (N bytes)` to stderr in every mode. Precedence is implemented at the merge points (explicit flags > `--in-file` > `-A/--arg-file`; duplicate keys last wins; jev `evidence=`/`claim=` file values append via `slices.Concat`).
- `internal/format` is pure formatting with no mode logic, colors or emoji. Callers choose between a formatter and `EmitJSON`.
- A tool result with `isError` returns `format.ErrToolError` (exit 1). In `--json` mode the full result still reaches stdout first.
- The `--client-secret` warning is written directly to stderr in every mode, `--json` included. Keep it that way.
- `internal/ui` reproduces go-gitmoji-cli's spinner look using bubbletea, bubbles and lipgloss directly. go-gitmoji-cli is deliberately not a dependency, because its `pkg/ui` hard-wires stdout and `os.Exit`.
- In the spinner, `fn`'s outcome is authoritative. A bubbletea failure never turns a successful `fn` into an error.

## Testing conventions

- **No test seams for transports.** HTTP tests use `httptest` with `mcp.NewStreamableHTTPHandler` wrapped around an in-process `*mcp.Server` (`newTestMCPServer` in `internal/cli/run_test.go`). stdio tests use the `TestHelperProcess` subprocess idiom in `internal/connection/connection_test.go`. OAuth tests use `httptest` fake authorization servers. Jev tests use fixture servers registering each flavor's tools with canned results (`addJkudishFixture`/`addJevUseFixture`/`addLegostinFixture` in `internal/cli/jev_test.go`), including auth-rejecting variants in both error shapes (CallTool error and isError result).
- CLI end-to-end tests go through `runRoot(t, args...)`, which captures stdout, stderr and ui decoration.
- **Don't use `t.Parallel()` in `cli`, `ui`, `auth` or `bws` tests.** `ui.Current`, the spinner writer (`ui.SetSpinnerOutput`) and `auth.TokenDir` are package globals, and internal/bws's credential cache rides the same `auth.TokenDir`. Tests point `auth.TokenDir` at `t.TempDir()` and restore it afterward.
- Credentials in tests are dummies derived per test and set with `t.Setenv`. Never put a usable-looking credential literal in source, examples or tests.
- Pre-connect validation errors are golden strings pinned by tests (`TestJevArgumentErrors`); when a message changes, change its test in the same commit. `examples/workflows/` must stay actionlint-clean — ci.yml's `examples` job enforces it.

## Repo conventions

- `.gitattributes` forces LF for every text file. A CRLF checkout breaks the source-scan and golden tests, and this repo lives on a Windows-mounted drive, so leave it in place.
- `WORKING_STATUS.json` (gitignored, never commit it) is the shared work-status ledger for agents and subagents. When an agent starts a planned task, it sets the task's status to `in_progress` and records itself as owner. When it finishes, it sets `done` or `blocked` and adds notes.
- Commit messages use conventional prefixes (`feat:`, `fix:`, `docs:`, `chore:`).
