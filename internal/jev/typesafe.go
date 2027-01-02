package jev

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/ConsulTent/mcpcli/internal/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// typesafe adapts TypeSafe's native System One API (POST
// https://api.typesafe.ai/v1/systemone, shapes per the OpenAPI at
// api.typesafe.ai/openapi.json) — the judgment provider the other flavors
// wrap. TypeSafe publishes no MCP server, so there is no tool inventory to
// detect: the flavor never joins the flavors slice (AdapterFor would carry
// a permanent dead arm) and selection is by URL host instead
// (IsTypesafeTarget). The exported Typesafe value lets the CLI drive the
// adapter directly once the host matched.
type typesafe struct{}

// Typesafe is the exported adapter value for the native target: never in
// flavors, selected by URL.
var Typesafe Adapter = typesafe{}

func (typesafe) Name() string { return "typesafe" }

// Detect always reports false: the native target has no MCP inventory to
// match, so it can never win AdapterFor's first-hit race.
func (typesafe) Detect([]*mcp.Tool) bool { return false }

func (typesafe) Vocabulary() []string { return []string{"systemone"} }

func (typesafe) Supports(op OpKind) Support {
	switch op {
	case OpKindNoul, OpKindChoice, OpKindScore:
		return Support{Supported: true, Via: "systemone"}
	case OpKindVerify:
		return Support{Note: "no claims-vs-evidence primitive; compose one noul per claim (state carries the evidence)"}
	case OpKindScreen:
		return Support{Note: "no injection-screener primitive; nearest: a noul on injection risk"}
	case OpKindGate:
		return Support{Note: "no PreToolUse gate; the API answers judgment questions only"}
	default:
		return Support{Note: "unknown op"}
	}
}

// IsTypesafeTarget reports whether a --url points at the TypeSafe API: the
// apex host or any subdomain of typesafe.ai, scheme-insensitive (the https
// rule itself is the wire client's gate). url.Parse lowercases the scheme
// but not the host, so the comparison lowercases explicitly — DNS is
// case-insensitive and a typed HTTPS://API.TYPESAFE.AI must match.
func IsTypesafeTarget(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.typesafe.ai" || strings.HasSuffix(host, ".typesafe.ai")
}

// TypesafeEndpoint resolves the wire endpoint from a base URL: an empty
// path or a bare "/" gets /v1/systemone; any other path is kept as-is (a
// gateway may live elsewhere). A query, fragment, or userinfo on the input
// is dropped: SystemOne is a fixed POST path, a query would only confuse
// it, and dropping userinfo never echoes embedded credentials — a named
// refusal like bws NormalizeURL's would only matter if the input were
// attacker-influenced, and this input is operator-set (--url or
// TYPESAFE_BASE_URL). An unparseable input is kept raw — the request-time
// URL parse fails loudly (the tus NewClient normalization posture).
func TypesafeEndpoint(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	path := u.EscapedPath()
	if path == "" || path == "/" {
		path = "/v1/systemone"
	}
	return u.Scheme + "://" + u.Host + path
}

// Build produces the one systemone call an op maps onto: a single request
// carrying {state, questions} (the model field is omitted — the API default
// applies). The state is the content the question refers to, so a missing
// --context fails here, at Build, instead of as a server-side 422 one round
// trip later.
func (a typesafe) Build(op OpKind, q Question) (string, map[string]any, error) {
	switch op {
	case OpKindNoul, OpKindChoice, OpKindScore:
		if q.Context == "" {
			return "", nil, opError(op, "the typesafe flavor requires --context (the request state is the content the question refers to)")
		}
	default:
		s := a.Supports(op)
		return "", nil, opError(op, "unsupported on the typesafe flavor: %s", s.Note)
	}
	question := map[string]any{"type": op.String(), "instructions": q.Text}
	switch op {
	case OpKindChoice:
		if len(q.Options) < 2 {
			return "", nil, opError(op, "a choice needs at least 2 options, got %d", len(q.Options))
		}
		if len(q.Options) > 255 {
			return "", nil, opError(op, "a choice takes at most 255 options, got %d", len(q.Options))
		}
		// Criteria is an object keyed label→label: --opt carries labels
		// only (the jevUse option-map precedent).
		criteria := make(map[string]string, len(q.Options))
		for _, label := range q.Options {
			criteria[label] = label
		}
		question["criteria"] = criteria
	case OpKindScore:
		if len(q.Levels) < 2 {
			return "", nil, opError(op, "a score needs at least 2 levels, got %d", len(q.Levels))
		}
		if len(q.Levels) > 10 {
			return "", nil, opError(op, "a score takes at most 10 levels, got %d", len(q.Levels))
		}
		question["criteria"] = q.Levels
	}
	return "systemone", map[string]any{
		"state":     q.Context,
		"questions": map[string]any{op.String(): question},
	}, nil
}

// Parse converts the systemone response's answers map — keyed by the ids
// Build sent — into verdicts, enforcing the per-op answer typing: a missing
// answer, a wrong discriminator, or a wrong-typed value is an error here,
// never a downstream panic. The noul canon holds: the probability itself
// carries the uncertainty, so a confidence field on a noul answer is
// ignored, and model/usage have no Verdict home and are dropped.
func (a typesafe) Parse(op OpKind, res *mcp.CallToolResult) ([]Verdict, error) {
	payload, err := resultPayload(res)
	if err != nil {
		return nil, opError(op, "%s", err)
	}
	var doc struct {
		Answers map[string]struct {
			Type          string             `json:"type"`
			Noul          *float64           `json:"noul"`
			Choice        *string            `json:"choice"`
			Confidence    *float64           `json:"confidence"`
			Score         *float64           `json:"score"`
			Legend        map[string]string  `json:"legend"`
			Probabilities map[string]float64 `json:"probabilities"`
		} `json:"answers"`
	}
	if err := decodePayload(payload, &doc); err != nil {
		return nil, opError(op, "%s", err)
	}
	answer, ok := doc.Answers[op.String()]
	if !ok {
		return nil, opError(op, "%s", &fieldError{field: "answers." + op.String()})
	}
	if answer.Type != op.String() {
		return nil, opError(op, "%s", &fieldError{field: "answers." + op.String() + ".type", got: answer.Type, want: op.String()})
	}
	switch op {
	case OpKindNoul:
		if answer.Noul == nil {
			return nil, opError(op, "%s", &fieldError{field: "answers.noul.noul"})
		}
		return []Verdict{{Type: op, Answer: *answer.Noul}}, nil
	case OpKindChoice:
		if answer.Choice == nil {
			return nil, opError(op, "%s", &fieldError{field: "answers.choice.choice"})
		}
		return []Verdict{{
			Type:          op,
			Answer:        *answer.Choice,
			Confidence:    answer.Confidence,
			Probabilities: answer.Probabilities,
		}}, nil
	case OpKindScore:
		if answer.Score == nil {
			return nil, opError(op, "%s", &fieldError{field: "answers.score.score"})
		}
		return []Verdict{{
			Type:          op,
			Answer:        *answer.Score,
			Confidence:    answer.Confidence,
			Probabilities: answer.Probabilities,
			Legend:        answer.Legend,
		}}, nil
	default:
		s := a.Supports(op)
		return nil, opError(op, "unsupported on the typesafe flavor: %s", s.Note)
	}
}

// Probes is the flavor's self-test battery: ONE probe. The API prices per
// request, so a single POST carries all three question types and proves
// every answer shape for a cent-fraction — and native verdicts never
// escalate, so one row is the whole matrix.
func (typesafe) Probes() []Probe {
	return []Probe{{
		Tool:  "systemone",
		Title: "noul, choice and score in one request",
		Args: map[string]any{
			"state": "battery self-test",
			"questions": map[string]any{
				"noul": map[string]any{
					"type":         "noul",
					"instructions": "2+2=4?",
				},
				"choice": map[string]any{
					"type":         "choice",
					"instructions": "next action?",
					"criteria":     map[string]string{"proceed": "keep going", "stop": "stop here"},
				},
				"score": map[string]any{
					"type":         "score",
					"instructions": "how routine is this self-test?",
					"criteria":     []string{"routine", "notable"},
				},
			},
		},
	}}
}

// ---------------------------------------------------------------------------
// The wire client — the tus thin-stdlib-client template: stdlib only,
// redirects never followed, one gate at the only Do site, bounded
// diagnostics.
// ---------------------------------------------------------------------------

// maxDiagBytes bounds non-2xx response bodies kept for error diagnostics
// and maxEchoChars bounds how much of a server-controlled string an error
// echoes — per-package copies of the tus client's pair
// (internal/tus/client.go), the same bounded-diagnostics discipline at both
// scales.
const (
	maxDiagBytes = 4096
	maxEchoChars = 64
)

// maxResponseBytes bounds a 2xx body read (8 MiB): the body is read through
// io.LimitReader(maxResponseBytes+1) — the infile cap+1 overflow form — so
// a too-large body is named as such instead of masquerading as a
// transport-truncated stream.
const maxResponseBytes = 8 << 20

// boundedEcho returns s's first maxEchoChars bytes, marked "...(truncated)"
// past that — the internal/bws marker the tus echo also carries. The 422
// detail is server-controlled and must never reach errors unbounded.
func boundedEcho(s string) string {
	if len(s) <= maxEchoChars {
		return s
	}
	return s[:maxEchoChars] + "...(truncated)"
}

// TypesafeClient is a thin System One HTTP client for one endpoint (the
// bws/tus thin-client posture: deliberately single-goroutine per run).
type TypesafeClient struct {
	endpoint string
	secret   string
	insecure bool
	http     *http.Client
}

// NewTypesafeClient builds a client for one System One endpoint. The secret
// is the bearer key channel (resolved by the caller from --client-secret,
// MCPCLI_CLIENT_SECRET or a bws:// reference — it rides the request, not
// the --auth mode); an empty secret sends a keyless POST whose 401 feeds
// IsAuthError (the --probe-on-auth-error skip posture). The transport is a
// Clone of http.DefaultTransport — preserving the proxy environment and
// HTTP/2 that a bare &http.Transport{} would silently drop — with
// InsecureSkipVerify under insecure: proxy + self-signed-MITM is exactly
// the --insecure demographic.
func NewTypesafeClient(endpoint, secret string, insecure bool) *TypesafeClient {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if insecure {
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{}
		}
		transport.TLSClientConfig.InsecureSkipVerify = true
	}
	return &TypesafeClient{
		endpoint: endpoint,
		secret:   secret,
		insecure: insecure,
		http: &http.Client{
			Transport: transport,
			// No credential re-POST to 307/308 targets, no silent
			// https→http downgrade: a redirect surfaces as its 3xx
			// status, never a follow.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// SystemOne POSTs one SystemOne request and returns the API document as a
// tool result, so the MCP-path parsing and rendering chain runs unchanged
// over the native flavor. The error classes, each with its shape:
//
//   - the plain-http gate and transport failures are Go errors with no
//     document (a dead network is not a rejected key; IsAuthError never
//     matches them);
//   - a 2xx body that breaks the read bound or fails to decode is a Go
//     error, never an IsError result — IsError is reserved for the
//     responder's own rejection, and our refusal must not dress up as the
//     API's answer;
//   - every non-2xx is an IsError result whose text is the status plus the
//     body's detail, so IsAuthError's token-bounded rule sees 401/402/403
//     through the echo.
func (c *TypesafeClient) SystemOne(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
	// THE GATE, before any request is built: the scheme must be https
	// unless the host is literal loopback AND insecure was opted in.
	// Unlike the tus send() gate this one is unconditional — the state
	// payload is the sensitive material even keyless, so
	// http://api.typesafe.ai with no secret still refuses where tus would
	// POST. The message wording names what actually travels (the judgment
	// state, plus the bearer key when one is resolved), diverging from the
	// credential-gate family on purpose: the family's "the credential sent
	// to it travels unencrypted" clause would be false in the keyless case.
	u, err := url.Parse(c.endpoint)
	if err != nil {
		return nil, fmt.Errorf("the endpoint %s does not parse: %w", boundedEcho(c.endpoint), err)
	}
	if u.Scheme != "https" && (!auth.IsLoopbackHost(u.Host) || !c.insecure) {
		return nil, fmt.Errorf("the request to %s is plain http; the judgment state (and the bearer key, when one is resolved) travels unencrypted — use https, or --insecure with a localhost/127.0.0.1 endpoint", boundedEcho(c.endpoint))
	}
	body, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// Low context on purpose: the URL rides in the error from
		// url.Error; wrapping it again would double the echo.
		return nil, fmt.Errorf("the systemone request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return statusResult(resp), nil
	}
	doc, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if len(doc) > maxResponseBytes {
		return nil, fmt.Errorf("response exceeds the %d MiB cap", maxResponseBytes>>20)
	}
	// The decode target is the generic map, never a typed struct:
	// resultPayload asserts the map, so a struct here would fail every
	// native 200 as "result is not a JSON object" — the client's bug
	// blamed on the API. model/usage are ignored (no Verdict home) and the
	// answers shape is Parse's jurisdiction.
	var raw map[string]any
	if err := json.Unmarshal(doc, &raw); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &mcp.CallToolResult{StructuredContent: raw}, nil
}

// statusResult reads a non-2xx response into an IsError result whose text
// is "<status>: <detail>" — the tus classifyStatus generic-wrapper
// precedent, with only a default arm: a 429 or 500 surfaces as the status
// it is, never mis-decoded as a 2xx body missing answers, and a redirect
// under ErrUseLastResponse lands here as its 3xx. The detail comes from the
// body's JSON `detail` field — a string, or a validation array compacted to
// loc=msg pairs — bounded by maxDiagBytes on the read and maxEchoChars on
// the echo; a body without a usable detail keeps the line status-only, so
// the status token stays available to IsAuthError's classification.
func statusResult(resp *http.Response) *mcp.CallToolResult {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxDiagBytes))
	var probe struct {
		Detail json.RawMessage `json:"detail"`
	}
	var detail string
	if json.Unmarshal(body, &probe) == nil && len(probe.Detail) > 0 {
		var text string
		if json.Unmarshal(probe.Detail, &text) == nil {
			detail = text
		} else {
			var items []struct {
				Loc  []any  `json:"loc"`
				Msg  string `json:"msg"`
				Type string `json:"type"`
			}
			if json.Unmarshal(probe.Detail, &items) == nil {
				parts := make([]string, 0, len(items))
				for _, it := range items {
					parts = append(parts, compactLoc(it.Loc)+"="+it.Msg+" ("+it.Type+")")
				}
				detail = strings.Join(parts, ", ")
			}
		}
	}
	line := fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	if detail != "" {
		line += ": " + boundedEcho(detail)
	}
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: line}},
	}
}

// compactLoc flattens a validation detail's loc array
// (["body","questions"]) into the dotted path its message names.
func compactLoc(loc []any) string {
	parts := make([]string, len(loc))
	for i, p := range loc {
		parts[i] = fmt.Sprint(p)
	}
	return strings.Join(parts, ".")
}
