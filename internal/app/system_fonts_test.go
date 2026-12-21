package app

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestListSystemFonts(t *testing.T) {
	fonts := listSystemFonts()
	if runtime.GOOS == "windows" && len(fonts) == 0 {
		t.Fatalf("expected non-empty system font list on Windows")
	}
	seen := map[string]bool{}
	var hasMono bool
	for _, f := range fonts {
		if strings.TrimSpace(f.Name) == "" {
			t.Fatalf("empty font name in listSystemFonts")
		}
		if strings.HasPrefix(f.Name, "@") {
			t.Fatalf("vertical @ font should be filtered out: %q", f.Name)
		}
		if seen[f.Name] {
			t.Fatalf("duplicate font entry: %q", f.Name)
		}
		seen[f.Name] = true
		if f.Mono {
			hasMono = true
		}
	}
	if runtime.GOOS == "windows" && !hasMono {
		t.Fatalf("expected at least one monospace font detected on Windows")
	}
}

func TestAppSettingsCustomFontFieldsRoundTrip(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.FontUI = "Microsoft YaHei UI"
	cfg.FontProse = "Noto Sans SC"
	cfg.FontTerminal = "Cascadia Mono"
	cfg.FontCode = "JetBrains Mono"

	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal AppSettings: %v", err)
	}
	var decoded domain.AppSettings
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal AppSettings: %v", err)
	}
	if decoded.FontUI != cfg.FontUI || decoded.FontProse != cfg.FontProse ||
		decoded.FontTerminal != cfg.FontTerminal || decoded.FontCode != cfg.FontCode {
		t.Fatalf("font fields did not round-trip: got %+v", decoded)
	}
	_ = context.Background()
}
