package holidays

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWave52ParseUpstreamPayloadTimorCodeCheck(t *testing.T) {
	// 1. Non-zero timor.tech code with empty holiday object MUST error, never return pending=true.
	days, pending, err := ParseUpstreamPayload(2028, []byte(`{"code":-1,"holiday":{}}`))
	if err == nil {
		t.Fatalf("expected error for timor code=-1, got days=%v pending=%v", days, pending)
	}
	if pending {
		t.Fatalf("timor code=-1 must NOT be classified as pending=true")
	}

	// 2. Non-zero timor.tech code even with holiday payload MUST error.
	if _, _, err := ParseUpstreamPayload(2027, []byte(`{"code":429,"holiday":{"01-01":{"holiday":true,"date":"2027-01-01"}}}`)); err == nil {
		t.Fatalf("expected error for timor code=429")
	}

	// 3. Invalid / null timor code MUST error.
	if _, _, err := ParseUpstreamPayload(2028, []byte(`{"code":"bad","holiday":{}}`)); err == nil {
		t.Fatalf("expected error for non-integer timor code")
	}
	if _, _, err := ParseUpstreamPayload(2028, []byte(`{"code":null,"holiday":{}}`)); err == nil {
		t.Fatalf("expected error for null timor code")
	}

	// 4. Valid code=0 with empty holiday map is legitimate pending=true.
	daysEmpty, pendingEmpty, errEmpty := ParseUpstreamPayload(2029, []byte(`{"code":0,"holiday":{}}`))
	if errEmpty != nil || !pendingEmpty || len(daysEmpty) != 0 {
		t.Fatalf("expected code=0 empty holiday to return pending=true, got days=%v pending=%v err=%v", daysEmpty, pendingEmpty, errEmpty)
	}

	// 5. Missing code field remains compatible when holiday entries exist.
	daysNoCode, pendingNoCode, errNoCode := ParseUpstreamPayload(2027, []byte(`{"holiday":{"01-01":{"holiday":true,"date":"2027-01-01"}}}`))
	if errNoCode != nil || pendingNoCode || daysNoCode["2027-01-01"] != "off" {
		t.Fatalf("expected timor payload without code field to parse cleanly, got days=%v pending=%v err=%v", daysNoCode, pendingNoCode, errNoCode)
	}
}

func TestWave52FetchYearPublicNotPublishedQuorum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old-relay/2029":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found\n"))
		case "/fastly/2029.json", "/jsdelivr/2029.json":
			w.WriteHeader(http.StatusNotFound)
		case "/timor-empty/2029":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"holiday":{}}`))
		case "/timor-err/2029":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":-1,"holiday":{}}`))
		case "/mirror-502/2029.json":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	// 1. Old relay plain-text 404 + 2 distinct public 404s + 1 failing mirror -> ErrNotPublishedYet!
	entry, err := FetchYear(context.Background(), 2029, FetchOptions{
		HTTPClient: srv.Client(),
		Sources: []SourceSpec{
			{Name: "starhelm-relay", URLTemplate: srv.URL + "/old-relay/%d"},
			{Name: "holiday-cn-fastly", URLTemplate: srv.URL + "/fastly/%d.json"},
			{Name: "holiday-cn-jsdelivr", URLTemplate: srv.URL + "/jsdelivr/%d.json"},
			{Name: "holiday-cn-github", URLTemplate: srv.URL + "/mirror-502/%d.json"},
		},
	})
	if !errors.Is(err, ErrNotPublishedYet) || entry.Source != "pending" {
		t.Fatalf("expected ErrNotPublishedYet when >=2 distinct public sources return 404 despite old relay/502, got entry=%+v err=%v", entry, err)
	}

	// 2. 1 public 404 + 1 public valid-empty (timor code=0) + 1 failing mirror -> ErrNotPublishedYet!
	entry2, err2 := FetchYear(context.Background(), 2029, FetchOptions{
		HTTPClient: srv.Client(),
		Sources: []SourceSpec{
			{Name: "holiday-cn-fastly", URLTemplate: srv.URL + "/fastly/%d.json"},
			{Name: "timor-tech", URLTemplate: srv.URL + "/timor-empty/%d"},
			{Name: "holiday-cn-github", URLTemplate: srv.URL + "/mirror-502/%d.json"},
		},
	})
	if !errors.Is(err2, ErrNotPublishedYet) || entry2.Source != "pending" {
		t.Fatalf("expected ErrNotPublishedYet for 1 public 404 + 1 valid-empty + 1 502, got entry=%+v err=%v", entry2, err2)
	}

	// 3. Duplicate source name only counts once -> 1 distinct public 404 + 502 MUST still error.
	_, err3 := FetchYear(context.Background(), 2029, FetchOptions{
		HTTPClient: srv.Client(),
		Sources: []SourceSpec{
			{Name: "holiday-cn-fastly", URLTemplate: srv.URL + "/fastly/%d.json"},
			{Name: "holiday-cn-fastly", URLTemplate: srv.URL + "/jsdelivr/%d.json"},
			{Name: "holiday-cn-github", URLTemplate: srv.URL + "/mirror-502/%d.json"},
		},
	})
	if err3 == nil || errors.Is(err3, ErrNotPublishedYet) {
		t.Fatalf("expected error (not ErrNotPublishedYet) when duplicate source name only gives 1 distinct public hit, got %v", err3)
	}

	// 4. 1 public 404 + timor API error (code=-1) MUST error (timor error must not count as public not-published).
	_, err4 := FetchYear(context.Background(), 2029, FetchOptions{
		HTTPClient: srv.Client(),
		Sources: []SourceSpec{
			{Name: "holiday-cn-fastly", URLTemplate: srv.URL + "/fastly/%d.json"},
			{Name: "timor-tech", URLTemplate: srv.URL + "/timor-err/%d"},
		},
	})
	if err4 == nil || errors.Is(err4, ErrNotPublishedYet) {
		t.Fatalf("expected error (not ErrNotPublishedYet) when timor returns code=-1, got %v", err4)
	}
}
