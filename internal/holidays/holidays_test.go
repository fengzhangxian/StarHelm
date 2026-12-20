package holidays

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseUpstreamPayloadAllFormats(t *testing.T) {
	// 1. NateScarlet/holiday-cn format
	days, pending, err := ParseUpstreamPayload(2027, []byte(`{
		"year": 2027,
		"days": [
			{"name": "元旦", "date": "2027-01-01", "isOffDay": true},
			{"name": "元旦调休", "date": "2027-01-04", "isOffDay": false},
			{"name": "wrong-year", "date": "2026-12-31", "isOffDay": true}
		]
	}`))
	if err != nil || pending {
		t.Fatalf("holiday-cn parse failed: pending=%v err=%v", pending, err)
	}
	if len(days) != 2 || days["2027-01-01"] != "off" || days["2027-01-04"] != "work" {
		t.Fatalf("unexpected holiday-cn days: %+v", days)
	}

	// 2. timor.tech format
	days2, pending2, err := ParseUpstreamPayload(2027, []byte(`{
		"code": 0,
		"holiday": {
			"01-01": {"holiday": true, "name": "元旦", "date": "2027-01-01"},
			"02-07": {"holiday": false, "name": "春节后补班", "date": "2027-02-07"}
		}
	}`))
	if err != nil || pending2 {
		t.Fatalf("timor parse failed: pending=%v err=%v", pending2, err)
	}
	if len(days2) != 2 || days2["2027-01-01"] != "off" || days2["2027-02-07"] != "work" {
		t.Fatalf("unexpected timor days: %+v", days2)
	}

	// 3. StarHelm Relay cached map format
	days3, pending3, err := ParseUpstreamPayload(2028, []byte(`{
		"year": 2028,
		"source": "holiday-cn-fastly",
		"days": {"2028-01-01": "off", "2028-01-02": "work"}
	}`))
	if err != nil || pending3 {
		t.Fatalf("relay parse failed: pending=%v err=%v", pending3, err)
	}
	if len(days3) != 2 || days3["2028-01-01"] != "off" || days3["2028-01-02"] != "work" {
		t.Fatalf("unexpected relay days: %+v", days3)
	}
}

func TestFetchYearFallbackAndRefreshDocument(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad/2027.json":
			w.WriteHeader(http.StatusBadGateway)
		case "/good/2027.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"year":2027,"days":[{"date":"2027-01-01","isOffDay":true},{"date":"2027-02-06","isOffDay":true},{"date":"2027-02-14","isOffDay":false}]}`))
		case "/bad/2028.json", "/good/2028.json":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	opts := FetchOptions{
		HTTPClient: srv.Client(),
		Sources: []SourceSpec{
			{Name: "primary-fail", URLTemplate: srv.URL + "/bad/%d.json"},
			{Name: "secondary-ok", URLTemplate: srv.URL + "/good/%d.json"},
		},
	}

	doc, changed, err := RefreshDocument(context.Background(), ParseCacheDocument(""), []int{2027, 2028}, false, opts)
	if err != nil {
		t.Fatalf("RefreshDocument err: %v", err)
	}
	if !changed {
		t.Fatalf("expected changed=true on initial fetch")
	}
	eff := EffectiveDays(&doc)
	if eff["2026-01-01"] != "off" {
		t.Fatalf("expected built-in 2026 preserved")
	}
	if eff["2027-01-01"] != "off" || eff["2027-02-14"] != "work" {
		t.Fatalf("expected dynamic 2027 days merged, got %q / %q", eff["2027-01-01"], eff["2027-02-14"])
	}
	if doc.Years["2028"].Source != "pending" || len(doc.Years["2028"].Days) != 0 {
		t.Fatalf("expected 2028 negative cached as pending, got %+v", doc.Years["2028"])
	}

	// Second call without force should skip both 2027 & 2028 cleanly.
	_, changed2, err2 := RefreshDocument(context.Background(), doc, []int{2027, 2028}, false, opts)
	if err2 != nil || changed2 {
		t.Fatalf("expected second refresh no-op, got changed=%v err=%v", changed2, err2)
	}
}

func TestShouldRefreshYearPolicy(t *testing.T) {
	nowDec := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	freshNext := &YearEntry{Year: 2027, FetchedAt: nowDec.Add(-2 * time.Hour), Days: map[string]string{}}
	if ShouldRefreshYear(2027, freshNext, nowDec) {
		t.Fatalf("expected empty next-year cache <24h not to refresh immediately")
	}
	staleNext := &YearEntry{Year: 2027, FetchedAt: nowDec.Add(-26 * time.Hour), Days: map[string]string{}}
	if !ShouldRefreshYear(2027, staleNext, nowDec) {
		t.Fatalf("expected empty next-year cache >24h in December to retry")
	}
	populatedNext := &YearEntry{
		Year: 2027, FetchedAt: nowDec.Add(-5 * 24 * time.Hour),
		Days: map[string]string{"2027-01-01": "off", "2027-01-02": "off", "2027-01-03": "off", "2027-05-01": "off", "2027-10-01": "off"},
	}
	if ShouldRefreshYear(2027, populatedNext, nowDec) {
		t.Fatalf("expected populated next-year cache <30d not to refresh")
	}
}
