# AGENTS.md

Workspace instructions for ZCode agents working in this repository.

mcpcli contributions are AI-assisted and follow a fixed workflow. Before
making any change, read — in this order:

1. `README.md` — the user-facing contract (flags, output modes, exit codes).
2. `CLAUDE.md` — architecture, conventions, and testing rules.
3. `CONTRIBUTING.md` — the required AI contribution workflow and the skills
   to load (superpowers planning/execution, $ponytail review, Go and samber
   Go skills).

While executing a planned task, keep `WORKING_STATUS.json` (repo root,
gitignored — never commit it) updated: `in_progress` + owner on start,
`done`/`blocked` + notes on finish.

## Using the mcp CLI (for AI agents)

This section is the programmatic contract for agents that shell out to the
`mcp` binary (for example to inspect an MCP server, call its tools, or check
protocol compatibility). Full human-facing detail lives in `README.md`. A
distilled, installable copy of this section ships as the `mcp-cli-usage`
skill: `/plugin marketplace add ConsulTent/mcpcli`.

### Contract

- Invocation: `mcp [flags] <command>`. Exactly one of `--command` or `--url`
  identifies the target (`auth logout` accepts either and never connects).
  The `tus` verbs are the other exception: `tus upload` targets a tus
  endpoint via `--api-url`, while `tus status`/`delete` take the staged
  upload's URL as their positional — none connect to an MCP server (`bws`
  is the same precedent — its verbs take their own flags, no
  `--command`/`--url`).
- Results go to stdout; decoration (progress lines, spinners) goes to stderr.
  Capture stdout only and stderr is irrelevant to parsing.
- `--json` makes every command print exactly one machine-readable JSON
  document (the SDK result object) on stdout and nothing else. Prefer it.
- Exit codes: `0` success, `1` any failure (bad flags, connect failure, tool
  error). Check the exit code before parsing. Two `jev` exceptions where a
  bad outcome is still data and exits `0`: escalated verdicts
  (`verdicts[].escalate`) and `jev check --probe --probe-on-auth-error
  skip` after a rejected provider key (`summary.auth_skipped > 0`). The tus
  twin is a within-verb asymmetry: `tus status` answers a 404 as data
  (`exists:false`, exit `0` — landed, expired, or swept), while `tus delete`
  of an absent upload (404/410) is a failure, exit `1`.
- Error paths: failed one-shot runs print the error as plain text on stderr —
  stdout may be empty. The exceptions are a tool result with `isError`
  (the full JSON result still reaches stdout first, then the command exits 1)
  and every `jev check` outcome after a successful connect: the report
  document always prints on stdout first — in `--json` and human modes —
  including no-flavor, aborted-battery and probe-error cases. The third
  exception is `bws get`, which aborts on the first failing ref: refs
  resolved before it still print — their `KEY=value` lines (or the partial
  `{secrets:[...]}` document in `--json`) reach stdout before the command
  exits 1. A connect failure still prints only the error (stdout may be
  empty).
- `--timeout` bounds each network operation (default 30s). Set it explicitly
  in scripts so a slow server cannot hang a step.
- Tool image/audio blocks render as one ASCII summary line each, never a
  base64 dump; resource blob contents print raw bytes unless `--outfile`
  diverts them. `--outfile` on `tools call`, `resources read`, and the REPL's
  `call`/`read` writes media content to files with MIME-derived extensions,
  printing `wrote …` notices to stderr in every mode.
- `--in-file [KEY=]PATH` (on `jev ask`/`screen`/`verify`, `tools call`,
  `prompts get`) reads a text input from a file (`-` for stdin, once per
  invocation; repeatable; 8 MiB cap; must be UTF-8 — invalid bytes are named
  with their offset). Values are ALWAYS raw strings, never JSON-decoded —
  unlike `--arg`. A bare PATH replaces the command's primary text (`jev ask`
  QUESTION, `jev screen` TEXT, mutually exclusive with the positional);
  `KEY=PATH` fills a named slot (`jev ask`: `context=` `evidence=`
  `priorities=`; `jev screen`: `purpose=`; `jev verify`: `claim=` `evidence=`
  — appending after flag values; `tools call`/`prompts get`: any argument
  key). Explicit flags beat files; sources load `-A` → `--in-file` → `--arg`.
  Each read prints `read <path> (N bytes)` to stderr in every mode. Prefer
  this over `$(cat file)` (argv caps, quoting, `/proc/<pid>/cmdline exposure)
  and over `-A -` + jq when the payload is one text value, not a JSON object.

### Global flags

| Flag | Default | Meaning |
|---|---|---|
| `--command` | | stdio server to launch, e.g. `"npx -y @modelcontextprotocol/server-filesystem /tmp"` |
| `--url` | | streamable HTTP endpoint of the MCP server |
| `--auth` | `none` | `none`, `bearer`, `client-credentials`, `oauth`, `basic` (HTTP only; stdio rejects it) |
| `--auth-flow` | `loopback` | OAuth flow: `loopback` or `manual`; only used with `--auth oauth`; `manual` reads a pasted code from stdin (headless-safe) |
| `--resource` | | request this resource (RFC 8707) instead of the server-advertised one (client-credentials auth) |
| `--protocol` | `auto` | `auto`, `draft`, or a protocol date such as `2025-06-18` |
| `--client-id` | | OAuth client ID or Basic username/email (env `MCPCLI_CLIENT_ID`) |
| `--client-secret` | | OAuth client secret / bearer token / Basic token (env `MCPCLI_CLIENT_SECRET`); flags win over env |
| `--env` | | environment variable for stdio servers as `KEY=VALUE` (repeatable; `VALUE` may be a `bws://` secret reference); expanded and injected only when the run spawns a stdio child |
| `--timeout` | `30s` | timeout for network operations |
| `--insecure` | `false` | skip TLS certificate validation (self-signed certs, any host) and allow credentials over plain http on localhost/127.0.0.1/::1 ONLY — every other plain-http target with auth fails before connecting (credentials never travel non-loopback plaintext); applies to MCP connections, `tus`, client-credentials discovery, and `bws`; every run of the flag prints a one-line warning to stderr in every mode; `--auth basic` + `--insecure` is rejected (drop `--insecure` or switch modes) |
| `--json` | `false` | one JSON document on stdout, no decoration |
| `--plain` | `false` | byte-ASCII output (no emoji/ANSI) |
| `--trace` | `false` | per-call round-trip timing report on stderr; with `--json`, ONE trace JSON doc on stderr (`{phases, sections[].calls[]{method,rtt_ms,req_bytes,resp_bytes,err}, totals}`) — stdout stays the one result document |
| `--verbose` | `false` | implies `--trace`; totals line adds wire vs client-internal time; the `boot` row is the handshake (on stdio: includes server-command startup, e.g. npx resolution) |
| `-i`, `--interactive` | `false` | line-based REPL (no subcommand) |
| `-v`, `--version` | | print `mcp version vX.Y.Z` |

### Commands (each example is the recipe)

Probe connectivity and see what the server offers:

```sh
mcp --url https://mcp.svelte.dev/mcp --json ping    # {"ok":true,"latency_ms":231,"via":"tools/list"}
mcp --url https://mcp.svelte.dev/mcp --json info    # name, version, protocolVersion, capabilities
```

`ping` verifies liveness with the best available method: plain ping on
sessions negotiated before 2026-07-28; on a 2026-07-28 session raw ping is
never attempted (the protocol removed it, and go-sdk v1.9.0+ refuses it
client-side — go-sdk#1378), so the first declared capability list call
verifies instead. The method used is named in the JSON `"via"` field; a
legacy server that removed ping is detected by its JSON-RPC `-32601` code.

Discover tools, then call one (arguments JSON-decode when they parse:
`count=3` is the number 3, `x={"a":1}` an object; repeated keys: last wins;
`-A file` loads a JSON object, `-` reads stdin; missing required arguments
fill from the tool's schema `default`s — named on stderr — unless `--strict`):

```sh
mcp --url "$SRV" --json tools list
mcp --url "$SRV" --json tools call resolve-library-id --arg query=svelte --arg libraryName=svelte
mcp --url "$SRV" --json tools call generate-logo --arg prompt="red circle" --outfile logo.png
```

A tool error (`isError: true`) still prints the full JSON result, exit 1.

Resources and prompts (prompt arguments are always raw strings):

```sh
mcp --url "$SRV" --json resources list
mcp --url "$SRV" --json resources read svelte://ai/overview.md
mcp --url "$SRV" --json resources read config://badge.png --outfile badge.png
mcp --url "$SRV" --json prompts list
mcp --url "$SRV" --json prompts get svelte-task --arg task="fix my component"
```

Spec-check an endpoint — one row per released protocol version plus `draft`,
and the negotiated native version (rejections are data, not failures):

```sh
mcp --url "$SRV" --json compat
# {"native":"2026-07-28","results":[{"version":"2025-11-25","status":"accepted","detail":"requested 2025-11-25; server negotiated 2025-06-18"}, ...]}
```

Credentials and headless OAuth (never launch a browser; `manual` prints the
authorization URL and reads the pasted code from stdin; tokens cache under
`os.UserConfigDir()/.mcpcli`):

```sh
export MCPCLI_CLIENT_ID=... MCPCLI_CLIENT_SECRET=...
mcp auth login --url "$SRV" --auth-flow manual --timeout 60s
mcp auth logout --url "$SRV"
```

Bitwarden Secrets Manager — `mcp bws login`/`logout`/`list`/`get` manage
cached machine-account logins and read secrets (`login` validates the token
with a live identity-server exchange and caches token + org id + instance
URLs; `logout` is strictly offline; `list` shows decrypted-name metadata
only; `get <ref>...` prints one `KEY=value` line per ref). The verbs take
the BARE ref (secret uuid or name) — a `bws://`-prefixed ref fails closed
naming the bare form. `bws://` references expand ONLY in `--env` values and
`--client-secret`; a ref in `--arg`/tool args stays literal. `MCPCLI_BWS_API_URL`
selects the instance when several are cached (`--api-url` flag > env >
single cached login); `MCPCLI_BWS_ACCESS_TOKEN` is the login-time token
input. Dummy-shape examples (substitute your own):

```sh
export MCPCLI_BWS_ACCESS_TOKEN="0.00000000-0000-0000-0000-000000000000.DUMMY_SECRET:AAAAAAAAAAAAAAAAAAAAAA=="
mcp bws login --org 00000000-0000-0000-0000-000000000001
mcp bws list
mcp bws get 00000000-0000-0000-0000-000000000002
mcp --url "$SRV" --auth bearer --client-secret bws://ci-token --json tools list
mcp --command "npx -y github-mcp-server" --env GITHUB_TOKEN=bws://github-pat --json tools list
mcp --command "npx -y @jkudish/jev-mcp" --env TYPESAFE_API_KEY=bws://jev --json jev check --probe --probe-on-auth-error skip
```

tus file uploads — `mcp tus upload`/`status`/`delete` push files to a tus
1.0.0 resumable-upload endpoint; `upload` targets the `--api-url` creation
endpoint (group-persistent), while `status`/`delete` take the staged
upload's URL as their positional — none of them connect to an MCP server.
Chunking is client-side (default 64 MiB; `--chunk-size` takes k/m/g
suffixes, `<= 0` keeps the default, a size ≥ the file disables chunking);
`--metadata KEY=VALUE` is repeatable (values raw strings, base64'd by the
client; keys visible ASCII without space/comma; `--client` default
`mcpcli` and `--filename` default the file's base name fill the two sugar
keys); `--retry` (default 3) bounds retry-classified PATCH failures;
`--resume URL` continues a staged upload (same host as `--api-url` only);
the failure line on stderr carries the staged URL (once the server has
one) and the last offset in every mode (stdout stays empty on failure):

```sh
mcp tus upload report.pdf --api-url http://localhost:8095/files/ --chunk-size 1m --json
# {"url":"…","offset":123456,"size":123456}          # offset == size on every success
mcp tus status http://localhost:8095/files/… --json
# {"url":"…","exists":true,"offset":4096,"length":123456}
# a 404 is data, exit 0: {"url":"…","exists":false,"offset":0,"length":0}
mcp tus delete http://localhost:8095/files/… --json
# {"url":"…","deleted":true}
```

Auth rides the full global `--auth` surface (`--auth bearer --client-secret
bws://ref` included). Client-credentials discovery requires https or a
loopback host (private/reserved literal-IP dials are rejected even over
https). No credential travels plain http outside localhost/127.0.0.1/::1
with `--insecure` — a non-loopback plain-http endpoint accepts no auth at
all; serve https (self-signed + `--insecure` works).

stdio servers (local tools) — pass the whole command line as one string:

```sh
mcp --command "npx -y @modelcontextprotocol/server-everything" --json tools list
```

Jev judgment servers — flavor-agnostic typed questions; `--json` prints ONE
canonical document (`{flavor, tool, verdicts[], escalated?}`) for every
flavor, so parse that shape and never the per-server formats. `ask` infers
the primitive from the flags (`--opt` choice, `--levels` score, else noul).
A `--url` on a `*.typesafe.ai` host targets TypeSafe's own System One API
natively — no MCP server, the flavor selected by the URL host; the key
rides `--client-secret` (`bws://` included), and `--context` is required
(the request state is the content the question refers to):

```sh
mcp --command "npx -y @jkudish/jev-mcp" --json jev ask "is the build green?" --context "$CI_LOG"
# {"flavor":"jkudish","tool":"jev_noul","verdicts":[{"type":"noul","answer":0.99,"label":"likely"}]}
mcp --command "jev-use serve" --json jev ask "ship or hold?" --opt ship --opt hold
mcp --command "npx -y @jkudish/jev-mcp" --json jev verify --claim "tests pass" --evidence "$CI_LOG"
# verdicts[].answer is verified|contradicted|unsupported|unknown; label is the action (auto|review)
mcp --command "npx -y @jkudish/jev-mcp" --json jev check   # flavor + support matrix
mcp --command "jev-use serve" --json jev gate write_file --input '{"path":"x.txt"}'
# gate checks one tool call; --input is inline JSON ("-" reads stdin), --state adds surrounding state
mcp --url https://api.typesafe.ai/v1/systemone --client-secret "$KEY" --json jev ask "is the build green?" --context "$CI_LOG"
# {"flavor":"typesafe","tool":"systemone","verdicts":[{"type":"noul","answer":0.99}]}
```
(answers above are the live model's; they vary per call)

Text-sized inputs read straight from files with `--in-file` — no `$(cat
file)` (argv caps, quoting, `/proc/<pid>/cmdline exposure). Bare `PATH`
replaces the question/text; `KEY=PATH` fills a slot. The `read …` notice
goes to stderr, so piped stdout stays exactly the one canonical JSON
document:

```sh
mcp --command "npx -y @jkudish/jev-mcp" --json jev screen \
  --in-file internal/cli/testdata/gutenberg-sample.txt --purpose "code review"
# verdicts[].answer is the screen action (pass|review|block|skip)
```

Combined usage — files carry the big payloads, flags the short ones; jev
`evidence=`/`claim=` file values append after the flag values:

```sh
mcp --command "npx -y @jkudish/jev-mcp" --json jev ask "is the build green?" \
  --context "release checklist" --in-file evidence=ci.log
mcp --command "npx -y @jkudish/jev-mcp" --json jev verify \
  --in-file claim=claim.txt --in-file evidence=test-output.log
mcp --command "npx -y @jkudish/jev-mcp" --json jev verify \
  --claim "no regressions" --in-file evidence=pr.diff --in-file evidence=ci.log
mcp --url "$SRV" --json tools call jev_review \
  -A defaults.json --in-file diff=pr.diff --arg request="final check"
```

Sources load in order `-A` → `--in-file` → `--arg`, later overriding per key,
so `--arg request="final check"` beats any `request` inside `defaults.json`.

Self-test a Jev server (one minimal question per tool, per-probe timeouts;
skip-on-auth keeps a dead provider key from failing CI). Real capture,
2026-10-30, live jkudish server:

```sh
mcp --command "npx -y @jkudish/jev-mcp" --json jev check --probe --probe-on-auth-error skip --timeout 60s
# {"flavor":"jkudish","matched":["jev_verify","jev_screen","jev_noul",...],
#  "ops":[{"op":"noul","via":"jev_noul","ok":true},{"op":"score","ok":false,"note":"no ordered-levels tool; ..."},...],
#  "probes":[{"tool":"jev_noul","status":"ok"},...],
#  "summary":{"ok":12,"escalate":0,"skipped":0,"auth_skipped":0,"errors":0}}
# summary gate for scripts: jq -e '.summary.auth_skipped == 0 and .summary.errors == 0'
```

Diff-sized payloads (PR review, logs) never go through `--arg` — argv limits
and JSON re-typing break on exactly the large inputs. A single text value
(one diff, one log, one message) rides `--in-file KEY=PATH` (recipes above);
a composed multi-value JSON payload — several fields built from different
sources — rides `jq -n | -A -`, and stdin is consumed before any connection
opens:

```sh
jq -n --rawfile diff pr.diff --arg request "$PR_TITLE" \
  '{request: $request, diff: $diff, tests: "see the pull request checks"}' \
  | mcp --command "npx -y @jkudish/jev-mcp" --json --timeout 120s tools call jev_review -A -
```

(The example workflows' request+diff pair now prefers
`--in-file request=pr-request.txt --in-file diff=pr.diff`; the jq form stays
for payloads no single text slot can carry.)

The REPL (`mcp -i --url ...`) holds one session open for many operations;
the prompt goes to stderr and results to stdout, so piped stdout stays
parseable. REPL commands: `help`, `tools`, `call NAME [JSON-OBJ] [--outfile FILE]`,
`resources`, `read URI [--outfile FILE]`, `prompts`, `get NAME [JSON-OBJ]`, `info`,
`ping`, `jev ask TEXT [--in-file …]`, `jev screen TEXT|--in-file …`,
`jev verify --in-file claim=… evidence=…`, `exit`/`quit`. Each line runs under
its own `--timeout` window. jev free text is the remaining tokens joined with
single spaces (no quoting in the REPL); `--in-file` slots work exactly as
one-shot, except `-` (stdin is the REPL's own input and is rejected). A
typesafe-host `--url` with `-i` is rejected pre-connect — "the REPL
speaks MCP; the typesafe API target is one-shot only
(jev ask/screen/verify/gate/check)".
