package jev

// Every credential-shaped value in this file is an obviously-synthetic
// constant assembled from inert fragments (see dummyKey); no real credential
// ever appears in test source.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// dummyKey assembles a synthetic bearer key from inert fragments — no
// credential-shaped literal for scanners, an obvious dummy by construction.
func dummyKey() string { return "dummy-key-" + "xyz" }

// structuredResult builds a successful tool result whose payload is JSON in
// StructuredContent — the shape the native client hands Parse.
func structuredResult(t *testing.T, doc string) *mcp.CallToolResult {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(doc), &raw); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	return &mcp.CallToolResult{StructuredContent: raw}
}

// argsJSON marshals a request map for order-insensitive comparison:
// encoding/json sorts map keys, so both sides compare byte-stable.
func argsJSON(t *testing.T, args map[string]any) string {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	return string(b)
}

// resultText extracts the text of an isError result.
func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) == 0 {
		t.Fatal("isError result carries no content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

// capture records the requests one fixture server received.
type capture struct {
	mu     sync.Mutex
	hits   int
	header http.Header
}

func (c *capture) record(r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hits++
	c.header = r.Header.Clone()
}

func (c *capture) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits
}

func (c *capture) gotHeader() http.Header {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.header
}

// serveTypesafe starts a canned-response fixture server answering every POST
// with one status and body; it returns the /v1/systemone endpoint and the
// request capture.
func serveTypesafe(t *testing.T, status int, body string) (string, *capture) {
	t.Helper()
	seen := &capture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.record(r)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1/systemone", seen
}

// TestTypesafeAdapterPins pins the exported adapter value: selection is by
// URL host, never by inventory, so the flavor must not join the flavors
// slice and Detect must never match.
func TestTypesafeAdapterPins(t *testing.T) {
	var _ Adapter = typesafe{} // compile pin: the type implements Adapter
	if Typesafe == nil {
		t.Fatal("the exported Typesafe adapter value is nil")
	}
	if Typesafe.Name() != "typesafe" {
		t.Fatalf("Name = %q, want typesafe", Typesafe.Name())
	}
	if Typesafe.Detect(tools("jev_noul", "jev_verify")) {
		t.Fatal("Detect returned true; the native flavor must never match an MCP inventory")
	}
	if Typesafe.Detect(nil) {
		t.Fatal("Detect(nil) returned true")
	}
	vocab := Typesafe.Vocabulary()
	if len(vocab) != 1 || vocab[0] != "systemone" {
		t.Fatalf("Vocabulary = %v, want [systemone]", vocab)
	}
	for _, f := range flavors {
		if f.Name() == "typesafe" {
			t.Fatal("typesafe joined the flavors slice; selection is by URL host")
		}
	}
}

// TestIsTypesafeTarget pins the host rule: the apex host and any subdomain
// match regardless of scheme, lookalike hosts do not, and a string without
// a parseable host does not.
func TestIsTypesafeTarget(t *testing.T) {
	tests := []struct {
		name   string
		rawURL string
		want   bool
	}{
		{"the api host", "https://api.typesafe.ai/v1/systemone", true},
		{"a regional subdomain over http", "http://api.us.typesafe.ai", true},
		{"the docs host", "https://docs.typesafe.ai/agent-skill", true},
		{"an uppercase host still matches", "https://API.Typesafe.AI", true},
		{"a dash lookalike host", "https://evil-typesafe.ai", false},
		{"a suffix lookalike host", "https://x.typesafe.ai.attacker.com", false},
		{"a schemeless string carries no host", "api.typesafe.ai", false},
		{"garbage", "garbage", false},
		{"unparseable", "://missing-scheme", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsTypesafeTarget(tt.rawURL); got != tt.want {
				t.Fatalf("IsTypesafeTarget(%q) = %v, want %v", tt.rawURL, got, tt.want)
			}
		})
	}
}

// TestTypesafeEndpoint pins endpoint resolution: the bare host and a bare
// root path get /v1/systemone, any other path is kept as-is, and a port
// rides along.
func TestTypesafeEndpoint(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"bare host appends the endpoint path", "https://api.typesafe.ai", "https://api.typesafe.ai/v1/systemone"},
		{"the endpoint path is kept", "https://api.typesafe.ai/v1/systemone", "https://api.typesafe.ai/v1/systemone"},
		{"a custom path is kept", "https://api.typesafe.ai/custom/gateway", "https://api.typesafe.ai/custom/gateway"},
		{"a bare root path is replaced", "https://api.typesafe.ai/", "https://api.typesafe.ai/v1/systemone"},
		{"a port rides along", "http://127.0.0.1:8095", "http://127.0.0.1:8095/v1/systemone"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := TypesafeEndpoint(tt.raw); got != tt.want {
				t.Fatalf("TypesafeEndpoint(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

// TestTypesafeSupports pins the op matrix: the three TypeSafe primitives ride
// the one systemone tool; verify/screen/gate are honestly named as absent.
func TestTypesafeSupports(t *testing.T) {
	tests := []struct {
		name string
		op   OpKind
		want Support
	}{
		{"noul", OpKindNoul, Support{Supported: true, Via: "systemone"}},
		{"choice", OpKindChoice, Support{Supported: true, Via: "systemone"}},
		{"score", OpKindScore, Support{Supported: true, Via: "systemone"}},
		{"verify", OpKindVerify, Support{Note: "no claims-vs-evidence primitive; compose one noul per claim (state carries the evidence)"}},
		{"screen", OpKindScreen, Support{Note: "no injection-screener primitive; nearest: a noul on injection risk"}},
		{"gate", OpKindGate, Support{Note: "no PreToolUse gate; the API answers judgment questions only"}},
		{"unknown", OpKindUnknown, Support{Note: "unknown op"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := (typesafe{}).Supports(tt.op); got != tt.want {
				t.Fatalf("Supports(%v) = %+v, want %+v", tt.op, got, tt.want)
			}
		})
	}
}

// TestTypesafeBuild pins the request mapping: one systemone call carrying
// {state, questions}, the state required (the API's contract), the choice
// and score caps, and the honest default arm. The request maps compare as
// JSON, so key order is irrelevant.
func TestTypesafeBuild(t *testing.T) {
	a := typesafe{}
	t.Run("noul request map", func(t *testing.T) {
		tool, args, err := a.Build(OpKindNoul, Question{Text: "2+2=4?", Context: "math class"})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if tool != "systemone" {
			t.Fatalf("tool = %q, want systemone", tool)
		}
		want := `{"questions":{"noul":{"instructions":"2+2=4?","type":"noul"}},"state":"math class"}`
		if got := argsJSON(t, args); got != want {
			t.Fatalf("args = %s, want %s", got, want)
		}
	})
	t.Run("choice criteria as a label map", func(t *testing.T) {
		tool, args, err := a.Build(OpKindChoice, Question{Text: "ship or hold?", Context: "release checklist", Options: []string{"ship", "hold"}})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if tool != "systemone" {
			t.Fatalf("tool = %q, want systemone", tool)
		}
		want := `{"questions":{"choice":{"criteria":{"hold":"hold","ship":"ship"},"instructions":"ship or hold?","type":"choice"}},"state":"release checklist"}`
		if got := argsJSON(t, args); got != want {
			t.Fatalf("args = %s, want %s", got, want)
		}
	})
	t.Run("score criteria as the levels array", func(t *testing.T) {
		tool, args, err := a.Build(OpKindScore, Question{Text: "how angry?", Context: "support ticket", Levels: []string{"calm", "concerned", "angry"}})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if tool != "systemone" {
			t.Fatalf("tool = %q, want systemone", tool)
		}
		want := `{"questions":{"score":{"criteria":["calm","concerned","angry"],"instructions":"how angry?","type":"score"}},"state":"support ticket"}`
		if got := argsJSON(t, args); got != want {
			t.Fatalf("args = %s, want %s", got, want)
		}
	})
	t.Run("a missing state fails at build", func(t *testing.T) {
		_, _, err := a.Build(OpKindNoul, Question{Text: "2+2=4?"})
		want := "jev noul: the typesafe flavor requires --context (the request state is the content the question refers to)"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("choice caps", func(t *testing.T) {
		for _, tt := range []struct {
			options int
			want    string
		}{
			{1, "jev choice: a choice needs at least 2 options, got 1"},
			{256, "jev choice: a choice takes at most 255 options, got 256"},
		} {
			q := Question{Text: "pick", Context: "s", Options: make([]string, tt.options)}
			for i := range q.Options {
				q.Options[i] = fmt.Sprintf("opt%d", i)
			}
			_, _, err := a.Build(OpKindChoice, q)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("%d options: err = %v, want %q", tt.options, err, tt.want)
			}
		}
	})
	t.Run("score caps", func(t *testing.T) {
		for _, tt := range []struct {
			levels int
			want   string
		}{
			{1, "jev score: a score needs at least 2 levels, got 1"},
			{11, "jev score: a score takes at most 10 levels, got 11"},
		} {
			q := Question{Text: "rate", Context: "s", Levels: make([]string, tt.levels)}
			for i := range q.Levels {
				q.Levels[i] = fmt.Sprintf("level%d", i)
			}
			_, _, err := a.Build(OpKindScore, q)
			if err == nil || err.Error() != tt.want {
				t.Fatalf("%d levels: err = %v, want %q", tt.levels, err, tt.want)
			}
		}
	})
	t.Run("unsupported ops carry the Supports note", func(t *testing.T) {
		for _, op := range []OpKind{OpKindVerify, OpKindScreen, OpKindGate, OpKindUnknown} {
			_, _, err := a.Build(op, Question{Context: "s"})
			want := fmt.Sprintf("jev %s: unsupported on the typesafe flavor: %s", op, a.Supports(op).Note)
			if err == nil || err.Error() != want {
				t.Fatalf("Build(%v): err = %v, want %q", op, err, want)
			}
		}
	})
}

// TestTypesafeParse pins the answers-map decoding against the OpenAPI answer
// shapes, the noul canon (no confidence), and the shape enforcement:
// missing answers, wrong-typed values and a wrong discriminator are errors.
func TestTypesafeParse(t *testing.T) {
	a := typesafe{}
	t.Run("noul verdict without confidence", func(t *testing.T) {
		vs, err := a.Parse(OpKindNoul, structuredResult(t, `{"answers":{"noul":{"type":"noul","noul":0.93}}}`))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		v := vs[0]
		if v.Type != OpKindNoul || v.Answer != 0.93 {
			t.Fatalf("verdict = %+v", v)
		}
		if v.Confidence != nil {
			t.Fatalf("confidence = %v, want nil (noul canon)", *v.Confidence)
		}
	})
	t.Run("a confidence field on a noul answer is ignored", func(t *testing.T) {
		vs, err := a.Parse(OpKindNoul, structuredResult(t, `{"answers":{"noul":{"type":"noul","noul":0.93,"confidence":0.5}}}`))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if vs[0].Confidence != nil {
			t.Fatalf("confidence = %v, want nil (noul canon ignores the field)", *vs[0].Confidence)
		}
	})
	t.Run("choice verdict with confidence and probabilities", func(t *testing.T) {
		vs, err := a.Parse(OpKindChoice, structuredResult(t, `{"answers":{"choice":{"type":"choice","choice":"refund","confidence":0.81,"probabilities":{"refund":0.81,"rebooking":0.14,"information":0.05}}}}`))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		v := vs[0]
		if v.Answer != "refund" || v.Confidence == nil || *v.Confidence != 0.81 {
			t.Fatalf("verdict = %+v", v)
		}
		if len(v.Probabilities) != 3 || v.Probabilities["rebooking"] != 0.14 {
			t.Fatalf("probabilities = %v", v.Probabilities)
		}
	})
	t.Run("score verdict with fractional score, legend and probabilities", func(t *testing.T) {
		vs, err := a.Parse(OpKindScore, structuredResult(t, `{"answers":{"score":{"type":"score","score":1.7,"confidence":0.7,"legend":{"0":"calm","1":"concerned","2":"angry"},"probabilities":{"0":0.1,"1":0.6,"2":0.3}}}}`))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		v := vs[0]
		if v.Answer != 1.7 || v.Confidence == nil || *v.Confidence != 0.7 {
			t.Fatalf("verdict = %+v", v)
		}
		if v.Legend["2"] != "angry" || v.Probabilities["1"] != 0.6 {
			t.Fatalf("legend = %v probabilities = %v", v.Legend, v.Probabilities)
		}
	})
	t.Run("a missing answers key is an error naming the field", func(t *testing.T) {
		_, err := a.Parse(OpKindNoul, structuredResult(t, `{"model":"systemone-1"}`))
		want := "jev noul: missing field: answers.noul"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("answers missing this op is an error naming the field", func(t *testing.T) {
		_, err := a.Parse(OpKindNoul, structuredResult(t, `{"answers":{"choice":{"type":"choice","choice":"refund"}}}`))
		want := "jev noul: missing field: answers.noul"
		if err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
	t.Run("a string noul is an error", func(t *testing.T) {
		if _, err := a.Parse(OpKindNoul, structuredResult(t, `{"answers":{"noul":{"type":"noul","noul":"high"}}}`)); err == nil {
			t.Fatal("Parse on a string noul succeeded, want error")
		}
	})
	t.Run("a wrong discriminator is an error naming the type field", func(t *testing.T) {
		_, err := a.Parse(OpKindNoul, structuredResult(t, `{"answers":{"noul":{"type":"choice","choice":"refund"}}}`))
		if err == nil {
			t.Fatal("Parse on a mismatched discriminator succeeded, want error")
		}
		if !strings.Contains(err.Error(), "answers.noul.type") || !strings.Contains(err.Error(), "expected noul") {
			t.Fatalf("err = %v, want it to name answers.noul.type and expect noul", err)
		}
	})
}

// TestTypesafeProbes pins the one-probe battery: the API prices per request,
// so one POST carries all three question types.
func TestTypesafeProbes(t *testing.T) {
	probes := (typesafe{}).Probes()
	if len(probes) != 1 {
		t.Fatalf("probes = %d, want 1", len(probes))
	}
	p := probes[0]
	if p.Tool != "systemone" || p.SkipReason != "" {
		t.Fatalf("probe = %+v", p)
	}
	if p.Title != "noul, choice and score in one request" {
		t.Fatalf("title = %q", p.Title)
	}
	if p.Args["state"] != "battery self-test" {
		t.Fatalf("state = %v, want battery self-test", p.Args["state"])
	}
	qs, ok := p.Args["questions"].(map[string]any)
	if !ok || len(qs) != 3 {
		t.Fatalf("questions = %v, want 3 entries", p.Args["questions"])
	}
	noul, ok := qs["noul"].(map[string]any)
	if !ok || noul["type"] != "noul" || noul["instructions"] != "2+2=4?" {
		t.Fatalf("noul = %v", qs["noul"])
	}
	choice, ok := qs["choice"].(map[string]any)
	if !ok || choice["type"] != "choice" || choice["instructions"] != "next action?" {
		t.Fatalf("choice = %v", qs["choice"])
	}
	criteria, ok := choice["criteria"].(map[string]string)
	if !ok || criteria["proceed"] != "keep going" || criteria["stop"] != "stop here" {
		t.Fatalf("choice criteria = %v", choice["criteria"])
	}
	score, ok := qs["score"].(map[string]any)
	if !ok || score["type"] != "score" || score["instructions"] != "how routine is this self-test?" {
		t.Fatalf("score = %v", qs["score"])
	}
	levels, ok := score["criteria"].([]string)
	if !ok || len(levels) != 2 || levels[0] != "routine" || levels[1] != "notable" {
		t.Fatalf("score criteria = %v", score["criteria"])
	}
}

// TestTypesafeClientSystemOne pins the wire client: document parity on 2xx,
// the bounded-read refusal, non-2xx detail extraction, the auth-classifier
// handoff, redirects refused, and the unconditional plain-http gate.
func TestTypesafeClientSystemOne(t *testing.T) {
	ctx := context.Background()
	args := map[string]any{"state": "battery self-test"}

	t.Run("200 carries the api document as structured content", func(t *testing.T) {
		endpoint, seen := serveTypesafe(t, http.StatusOK, `{"model":"systemone-1","answers":{"noul":{"type":"noul","noul":0.93}},"usage":{"input_tokens":11,"output_tokens":4}}`)
		res, err := NewTypesafeClient(endpoint, dummyKey(), true).SystemOne(ctx, args)
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if res.IsError {
			t.Fatalf("result = %+v, want a document", res)
		}
		raw, ok := res.StructuredContent.(map[string]any)
		if !ok {
			t.Fatalf("structured content = %T, want a map", res.StructuredContent)
		}
		answers, ok := raw["answers"].(map[string]any)
		if !ok || answers["noul"] == nil {
			t.Fatalf("answers = %v", raw["answers"])
		}
		if raw["model"] != "systemone-1" || raw["usage"] == nil {
			t.Fatalf("document fields were filtered: %v", raw)
		}
		if seen.count() != 1 {
			t.Fatalf("hits = %d, want 1", seen.count())
		}
		h := seen.gotHeader()
		if h.Get("Content-Type") != "application/json" {
			t.Fatalf("content-type = %q, want application/json", h.Get("Content-Type"))
		}
		if want := "Bearer " + dummyKey(); h.Get("Authorization") != want {
			t.Fatalf("authorization = %q, want %q", h.Get("Authorization"), want)
		}
	})
	t.Run("a resolved secret rides the header, an empty one sends none", func(t *testing.T) {
		endpoint, seen := serveTypesafe(t, http.StatusOK, `{}`)
		if _, err := NewTypesafeClient(endpoint, "", true).SystemOne(ctx, args); err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if h := seen.gotHeader(); h.Get("Authorization") != "" {
			t.Fatalf("authorization = %q, want none", h.Get("Authorization"))
		}
	})
	t.Run("an oversized 2xx body is a go error, never an isError result", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(bytes.Repeat([]byte("a"), maxResponseBytes+1))
		}))
		t.Cleanup(srv.Close)
		res, err := NewTypesafeClient(srv.URL+"/v1/systemone", "", true).SystemOne(ctx, args)
		if err == nil {
			t.Fatal("SystemOne succeeded on an oversized body, want error")
		}
		if !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("err = %v, want it to name the cap", err)
		}
		if res != nil {
			t.Fatalf("res = %+v, want nil (the refusal must not dress up as the api's answer)", res)
		}
	})
	t.Run("a non-json 2xx body is a decode go error", func(t *testing.T) {
		endpoint, _ := serveTypesafe(t, http.StatusOK, "not json")
		res, err := NewTypesafeClient(endpoint, "", true).SystemOne(ctx, args)
		if err == nil || !strings.Contains(err.Error(), "decode response") {
			t.Fatalf("err = %v, want a decode error", err)
		}
		if res != nil {
			t.Fatalf("res = %+v, want nil", res)
		}
	})
	t.Run("400 detail rides the isError text", func(t *testing.T) {
		endpoint, _ := serveTypesafe(t, http.StatusBadRequest, `{"detail":"bad"}`)
		res, err := NewTypesafeClient(endpoint, "", true).SystemOne(ctx, args)
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if !res.IsError {
			t.Fatalf("result = %+v, want isError", res)
		}
		if got := resultText(t, res); got != "400 Bad Request: bad" {
			t.Fatalf("text = %q, want %q", got, "400 Bad Request: bad")
		}
	})
	t.Run("401 classifies through the house auth check", func(t *testing.T) {
		endpoint, _ := serveTypesafe(t, http.StatusUnauthorized, `{"detail":"invalid key"}`)
		res, err := NewTypesafeClient(endpoint, "", true).SystemOne(ctx, args)
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if !res.IsError {
			t.Fatalf("result = %+v, want isError", res)
		}
		text := resultText(t, res)
		if text != "401 Unauthorized: invalid key" {
			t.Fatalf("text = %q, want %q", text, "401 Unauthorized: invalid key")
		}
		if !IsAuthError(errors.New(text)) {
			t.Fatalf("IsAuthError(%q) = false, want true", text)
		}
	})
	t.Run("422 detail array compacts to loc=msg pairs", func(t *testing.T) {
		endpoint, _ := serveTypesafe(t, http.StatusUnprocessableEntity, `{"detail":[{"loc":["body","questions"],"msg":"required","type":"missing"}]}`)
		res, err := NewTypesafeClient(endpoint, "", true).SystemOne(ctx, args)
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if !res.IsError {
			t.Fatalf("result = %+v, want isError", res)
		}
		want := "422 Unprocessable Entity: body.questions=required (missing)"
		if got := resultText(t, res); got != want {
			t.Fatalf("text = %q, want %q", got, want)
		}
	})
	t.Run("429 without detail stays status-only", func(t *testing.T) {
		endpoint, _ := serveTypesafe(t, http.StatusTooManyRequests, "")
		res, err := NewTypesafeClient(endpoint, "", true).SystemOne(ctx, args)
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if got := resultText(t, res); got != "429 Too Many Requests" {
			t.Fatalf("text = %q, want the bare status", got)
		}
	})
	t.Run("a long detail bounded echo", func(t *testing.T) {
		long := strings.Repeat("x", maxEchoChars+10)
		endpoint, _ := serveTypesafe(t, http.StatusBadRequest, fmt.Sprintf(`{"detail":%q}`, long))
		res, err := NewTypesafeClient(endpoint, "", true).SystemOne(ctx, args)
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if !res.IsError {
			t.Fatalf("result = %+v, want isError", res)
		}
		text := resultText(t, res)
		if !strings.HasSuffix(text, "...(truncated)") {
			t.Fatalf("text %q lacks the bounded-echo marker", text)
		}
		if !strings.Contains(text, strings.Repeat("x", maxEchoChars)) {
			t.Fatalf("text %q lacks the first %d detail chars", text, maxEchoChars)
		}
		if strings.Contains(text, strings.Repeat("x", maxEchoChars+1)) {
			t.Fatalf("text %q echoes the detail past maxEchoChars", text)
		}
	})
	t.Run("a redirect is refused as its 3xx status", func(t *testing.T) {
		seen := &capture{}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen.record(r)
			// A relative Location re-hits this same handler if the client
			// follows, so the hit count below proves it did not.
			http.Redirect(w, r, "/elsewhere", http.StatusMovedPermanently)
		}))
		t.Cleanup(srv.Close)
		res, err := NewTypesafeClient(srv.URL+"/v1/systemone", "", true).SystemOne(ctx, args)
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if !res.IsError {
			t.Fatalf("result = %+v, want the 3xx refused as isError", res)
		}
		if got := resultText(t, res); got != "301 Moved Permanently" {
			t.Fatalf("text = %q, want the bare 3xx status (never a follow)", got)
		}
		if n := seen.count(); n != 1 {
			t.Fatalf("hits = %d, want 1 (the redirect must not be followed)", n)
		}
	})
	t.Run("plain http on loopback is allowed with insecure", func(t *testing.T) {
		// httptest.NewServer serves plain http on 127.0.0.1.
		endpoint, seen := serveTypesafe(t, http.StatusOK, `{"answers":{"noul":{"type":"noul","noul":0.93}}}`)
		res, err := NewTypesafeClient(endpoint, "", true).SystemOne(ctx, args)
		if err != nil {
			t.Fatalf("SystemOne: %v", err)
		}
		if res.IsError {
			t.Fatalf("result = %+v, want a document", res)
		}
		if seen.count() != 1 {
			t.Fatalf("hits = %d, want 1", seen.count())
		}
	})
	t.Run("plain http on loopback is refused without insecure", func(t *testing.T) {
		endpoint, seen := serveTypesafe(t, http.StatusOK, `{}`)
		res, err := NewTypesafeClient(endpoint, "", false).SystemOne(ctx, args)
		if err == nil {
			t.Fatal("SystemOne succeeded over plain http without insecure, want refusal")
		}
		if res != nil {
			t.Fatalf("res = %+v, want nil", res)
		}
		want := fmt.Sprintf("the request to %s is plain http; the judgment state (and the bearer key, when one is resolved) travels unencrypted — use https, or --insecure with a localhost/127.0.0.1 endpoint", endpoint)
		if err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
		if seen.count() != 0 {
			t.Fatalf("hits = %d, want 0 (the gate must refuse pre-Do)", seen.count())
		}
	})
	t.Run("plain http off loopback is refused even with insecure", func(t *testing.T) {
		// The gate must refuse before any dial: no fixture server is in
		// play, and the endpoint never gets contacted.
		res, err := NewTypesafeClient("http://api.typesafe.ai/v1/systemone", "", true).SystemOne(ctx, args)
		if err == nil {
			t.Fatal("SystemOne succeeded over non-loopback plain http, want refusal")
		}
		if res != nil {
			t.Fatalf("res = %+v, want nil", res)
		}
		want := "the request to http://api.typesafe.ai/v1/systemone is plain http; the judgment state (and the bearer key, when one is resolved) travels unencrypted — use https, or --insecure with a localhost/127.0.0.1 endpoint"
		if err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	})
}
