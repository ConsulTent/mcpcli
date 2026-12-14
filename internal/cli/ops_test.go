package cli

import (
	"errors"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestFallbackMethod pins the fallback precedence: the first declared
// capability in tools/list -> resources/list -> prompts/list order wins, and
// a server declaring none has no fallback.
func TestFallbackMethod(t *testing.T) {
	tests := []struct {
		name string
		caps *mcp.ServerCapabilities
		want string
	}{
		{"none", nil, ""},
		{"tools_only", &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}, "tools/list"},
		{"resources_only", &mcp.ServerCapabilities{Resources: &mcp.ResourceCapabilities{}}, "resources/list"},
		{"prompts_only", &mcp.ServerCapabilities{Prompts: &mcp.PromptCapabilities{}}, "prompts/list"},
		{"precedence", &mcp.ServerCapabilities{
			Prompts:   &mcp.PromptCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
			Tools:     &mcp.ToolCapabilities{},
		}, "tools/list"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := fallbackMethod(tt.caps); got != tt.want {
				t.Errorf("fallbackMethod(%v) = %q, want %q", tt.caps, got, tt.want)
			}
		})
	}
}

// TestIsMethodNotFound: the detector matches the JSON-RPC -32601 code
// (spec-mandated for unknown methods) through %w wrapping chains, and
// nothing broader — code-based, never error-text sniffing, so a future SDK
// rewording its messages cannot re-break the fallback.
func TestIsMethodNotFound(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "method_not_found_code",
			err:  &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound},
			want: true,
		},
		{
			name: "wrapped_through_calling_frame",
			err:  fmt.Errorf(`calling "ping": %w`, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "Method ping not found"}),
			want: true,
		},
		{name: "nil", err: nil, want: false},
		{name: "other_code", err: &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams}, want: false},
		{name: "other_code_wrapped", err: fmt.Errorf("sending %q: %w", "ping", &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest}), want: false},
		{
			// Text-only errors carry no code: a transport-level failure is not
			// a method-not-found verdict.
			name: "text_only_without_code",
			err:  errors.New(`calling "ping": sending "ping": Method ping not found: rejected by transport: Not Found`),
			want: false,
		},
		{name: "header_mismatch", err: &jsonrpc.Error{Code: -32020, Message: "Header mismatch"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isMethodNotFound(tt.err); got != tt.want {
				t.Errorf("isMethodNotFound(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
