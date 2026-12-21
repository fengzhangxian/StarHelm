package relay

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAdminUIWave20UXAndContrastPolish(t *testing.T) {
	cssBytes, err := adminUIFS.ReadFile("admin_ui/app.css")
	if err != nil {
		t.Fatalf("read admin_ui/app.css: %v", err)
	}
	htmlBytes, err := adminUIFS.ReadFile("admin_ui/index.html")
	if err != nil {
		t.Fatalf("read admin_ui/index.html: %v", err)
	}
	jsBytes, err := adminUIFS.ReadFile("admin_ui/app.js")
	if err != nil {
		t.Fatalf("read admin_ui/app.js: %v", err)
	}

	css := string(cssBytes)
	html := string(htmlBytes)
	js := string(jsBytes)

	// 0) Guardrails: valid UTF-8, zero U+FFFD, zero native dialogs, zero <datalist>, balanced CSS braces
	for name, raw := range map[string][]byte{
		"admin_ui/app.css":    cssBytes,
		"admin_ui/index.html": htmlBytes,
		"admin_ui/app.js":     jsBytes,
	} {
		if !utf8.Valid(raw) {
			t.Fatalf("%s is not valid UTF-8", name)
		}
		text := string(raw)
		if strings.ContainsRune(text, '\uFFFD') {
			t.Fatalf("%s contains U+FFFD replacement character", name)
		}
		for _, forbidden := range []string{"window.confirm", "confirm(", "window.alert", "alert(", "window.prompt", "prompt(", "<datalist"} {
			if strings.Contains(text, forbidden) {
				t.Fatalf("%s contains forbidden token %q", name, forbidden)
			}
		}
	}

	braceDepth := 0
	for i := 0; i < len(css); i++ {
		switch css[i] {
		case '{':
			braceDepth++
		case '}':
			braceDepth--
			if braceDepth < 0 {
				t.Fatalf("admin_ui/app.css has unbalanced closing brace at byte %d", i)
			}
		}
	}
	if braceDepth != 0 {
		t.Fatalf("admin_ui/app.css has %d unclosed braces", braceDepth)
	}

	// 1) Contrast fixes in app.css
	if !strings.Contains(css, "--text-muted: #8494AA;") {
		t.Fatalf("expected dark mode --text-muted to be brightened to #8494AA")
	}
	if !strings.Contains(css, `html[data-theme="light"] .btn-warn-ghost:hover:not(:disabled)`) {
		t.Fatalf("expected light mode .btn-warn-ghost hover rule in app.css")
	}

	// 2) Audit/Events search preservation, drill-down filters, and stateful load-more pagination
	for _, needle := range []string{
		`data-goto-events="1" data-event-severity="warn" data-event-query="rate_limit"`,
		`data-goto-events="1" data-event-severity="error" data-event-query=""`,
		"auditLimit:",
		"eventLimit:",
		`data-load-more="audit"`,
		`data-load-more="events"`,
		"auditSearchTimer",
		"eventSearchTimer",
		"renderAuditListOnly",
		"renderEventsListOnly",
	} {
		if !strings.Contains(js, needle) {
			t.Fatalf("expected admin_ui/app.js to contain %q", needle)
		}
	}
	if strings.Contains(js, "new URLSearchParams({ limit: '150' })") {
		t.Fatalf("expected hardcoded limit: '150' to be replaced with stateful auditLimit/eventLimit")
	}

	// 3) Modal Enter-key submission (IME-safe) & Space Detail Drawer header actions + in-place refresh
	for _, needle := range []string{
		"function bindModalEnterSubmit(",
		"e.isComposing",
		`data-drawer-space-edit=`,
		`data-drawer-space-freeze=`,
		`data-drawer-space-delete=`,
		"openSpaceDetailDrawer(d.spaceId, { inPlace: true })",
		"preserveScroll",
	} {
		if !strings.Contains(js, needle) {
			t.Fatalf("expected admin_ui/app.js to contain %q", needle)
		}
	}
	if got := strings.Count(js, "bindModalEnterSubmit("); got < 7 {
		// 1 definition + 6 modal call sites
		t.Fatalf("expected bindModalEnterSubmit definition + 6 modal usages, got %d occurrences", got)
	}
	if !strings.Contains(html, `id="drawerActions"`) {
		t.Fatalf("expected admin_ui/index.html to contain #drawerActions slot in drawer header")
	}

	// 4) Dynamic default quota label & manual refresh badge sync
	if strings.Contains(js, ">默认 500 MB<") {
		t.Fatalf("expected hardcoded '默认 500 MB' chip label to be replaced with dynamic quota label")
	}
	for _, needle := range []string{
		"getDefaultSpaceQuotaBytes()",
		"fmtQuotaLabel(",
		"refreshBadgeCounts();",
	} {
		if !strings.Contains(js, needle) {
			t.Fatalf("expected admin_ui/app.js to contain %q", needle)
		}
	}
}

func TestAdminUIWave38DoubleSubmitAndIMEEscapeGuards(t *testing.T) {
	jsBytes, err := adminUIFS.ReadFile("admin_ui/app.js")
	if err != nil {
		t.Fatalf("read admin_ui/app.js: %v", err)
	}
	js := string(jsBytes)

	createInviteGuard := "const form = $('createInviteForm');\n    if (form) {\n      form.addEventListener('submit', async (e) => {\n        e.preventDefault();\n        const btn = $('createInviteSubmitBtn');\n        if (btn.disabled) return;"
	if !strings.Contains(js, createInviteGuard) {
		t.Fatalf("expected #createInviteForm submit handler to guard with `if (btn.disabled) return;` right after e.preventDefault()")
	}

	loginGuard := "$('loginForm').addEventListener('submit', async (e) => {\n      e.preventDefault();\n      const btn = $('loginSubmitBtn');\n      if (btn.disabled) return;"
	if !strings.Contains(js, loginGuard) {
		t.Fatalf("expected #loginForm submit handler to guard with `if (btn.disabled) return;` right after e.preventDefault()")
	}

	escapeIMEGuard := "document.addEventListener('keydown', (e) => {\n      if (e.isComposing || e.keyCode === 229) return;\n      if (e.key === 'Escape') {"
	if !strings.Contains(js, escapeIMEGuard) {
		t.Fatalf("expected global keydown Escape handler to guard against IME composition (`e.isComposing || e.keyCode === 229`)")
	}
}
