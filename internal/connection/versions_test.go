package connection

import (
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sdkVersionsGolden is what mcp.SupportedProtocolVersions() returns for the
// pinned go-sdk (newest first). The test below fails if the SDK ever
// changes the list, prompting a revisit of KnownVersions.
var sdkVersionsGolden = []string{"2026-07-28", "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

func TestSDKVersionsMatchPinnedSDK(t *testing.T) {
	got := mcp.SupportedProtocolVersions()
	if !slices.Equal(got, sdkVersionsGolden) {
		t.Fatalf("SupportedProtocolVersions() = %v, want %v; revisit KnownVersions and the draft rule", got, sdkVersionsGolden)
	}
}

func TestResolveVersionAuto(t *testing.T) {
	v, err := ResolveVersion("auto")
	if err != nil {
		t.Fatalf("ResolveVersion(auto) error: %v", err)
	}
	if v != "" {
		t.Fatalf("ResolveVersion(auto) = %q, want empty string (SDK default negotiation)", v)
	}
}

func TestResolveVersionDraft(t *testing.T) {
	v, err := ResolveVersion("draft")
	if err != nil {
		t.Fatalf("ResolveVersion(draft) error: %v", err)
	}
	want := ""
	for _, s := range mcp.SupportedProtocolVersions() {
		if s > want {
			want = s
		}
	}
	if v != want {
		t.Fatalf("ResolveVersion(draft) = %q, want lexicographic max %q of %v", v, want, mcp.SupportedProtocolVersions())
	}
}

func TestResolveVersionKnownDates(t *testing.T) {
	for _, want := range KnownVersions {
		v, err := ResolveVersion(want)
		if err != nil {
			t.Fatalf("ResolveVersion(%q) error: %v", want, err)
		}
		if v != want {
			t.Fatalf("ResolveVersion(%q) = %q, want identity", want, v)
		}
	}
}

func TestResolveVersionUnknown(t *testing.T) {
	for _, bad := range []string{"", "bogus", "2023-01-01", "AUTO", "latest"} {
		v, err := ResolveVersion(bad)
		if err == nil {
			t.Fatalf("ResolveVersion(%q) = %q, want error", bad, v)
		}
	}
}
