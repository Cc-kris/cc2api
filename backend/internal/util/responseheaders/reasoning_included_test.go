package responseheaders

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

func TestReasoningIncludedHeaderDefaultAndForceRemove(t *testing.T) {
	src := http.Header{
		"x-ReAsOnInG-InClUdEd": {"1"},
		"X-Provider-Internal":  {"not-allowlisted"},
	}
	dst := make(http.Header)
	WriteFilteredHeaders(dst, src, nil)
	if got := dst.Get("X-Reasoning-Included"); got != "1" {
		t.Fatalf("reasoning inclusion signal lost: got %q", got)
	}
	if got := dst.Get("X-Provider-Internal"); got != "" {
		t.Fatalf("unrelated provider header passed through: got %q", got)
	}
	override := CompileHeaderFilter(config.ResponseHeaderConfig{
		Enabled: true, ForceRemove: []string{" X-Reasoning-Included "},
	})
	if got := FilterHeaders(src, override).Get("X-Reasoning-Included"); got != "" {
		t.Fatalf("force-remove did not override the default: got %q", got)
	}
}
