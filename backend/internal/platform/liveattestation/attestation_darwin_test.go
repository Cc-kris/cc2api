//go:build darwin

package liveattestation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDarwinProviderCheckDetectsMissingAppAndRuntime(t *testing.T) {
	if runtime.GOARCH != "arm64" {
		p := &darwinProvider{appPaths: []string{filepath.Join(t.TempDir(), "Missing.app")}}
		err := p.Check(context.Background())
		if err == nil {
			t.Fatal("expected Intel macOS Check() to return an error")
		}
		return
	}

	missing := &darwinProvider{appPaths: []string{filepath.Join(t.TempDir(), "ChatGPT.app")}}
	if err := missing.Check(context.Background()); !errors.Is(err, ErrChatGPTAppMissing) {
		t.Fatalf("missing app Check() error = %v, want ErrChatGPTAppMissing", err)
	}

	fakeApp := filepath.Join(t.TempDir(), "ChatGPT.app")
	if err := os.MkdirAll(filepath.Join(fakeApp, "Contents", "Resources"), 0o755); err != nil {
		t.Fatal(err)
	}
	incomplete := &darwinProvider{appPaths: []string{fakeApp}}
	if err := incomplete.Check(context.Background()); !errors.Is(err, ErrChatGPTAppMissing) {
		t.Fatalf("incomplete app Check() error = %v, want ErrChatGPTAppMissing", err)
	}
}

func TestTruncateSignal(t *testing.T) {
	if got := truncateSignal("   ", 8, "fallback"); got != "fallback" {
		t.Fatalf("got %q, want fallback", got)
	}
	if got := truncateSignal("abcdefghij", 4, "fallback"); got != "abcd" {
		t.Fatalf("got %q, want abcd", got)
	}
}
