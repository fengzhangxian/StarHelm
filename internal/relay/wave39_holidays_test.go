package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"starhelm/internal/holidays"
)

func TestWave39RelayServesBuiltinInsteadOfPendingOnUpstream404(t *testing.T) {
	upstream404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream404.Close()

	dataDir := t.TempDir()
	srv, err := NewServer(ServerConfig{
		SyncDataDir: dataDir,
		NowFunc:     func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	hc := srv.holidayCache()
	hc.fetchOpts = holidays.FetchOptions{
		HTTPClient: upstream404.Client(),
		Sources: []holidays.SourceSpec{
			{Name: "mock-upstream", URLTemplate: upstream404.URL + "/%d.json"},
		},
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Year 2026 has built-in statutory days: upstream 404 MUST serve builtin instead of caching pending.
	resp, err := ts.Client().Get(ts.URL + "/v1/holidays/2026")
	if err != nil {
		t.Fatalf("GET /v1/holidays/2026: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d", resp.StatusCode)
	}
	var payload struct {
		Year    int               `json:"year"`
		Source  string            `json:"source"`
		Pending bool              `json:"pending"`
		Days    map[string]string `json:"days"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.Pending {
		t.Fatalf("expected pending=false for built-in year 2026, got payload=%+v", payload)
	}
	if payload.Source != "builtin" {
		t.Fatalf("expected source=builtin, got %q", payload.Source)
	}
	if payload.Days["2026-01-01"] != "off" || payload.Days["2026-01-04"] != "work" {
		t.Fatalf("expected built-in 2026 schedule days, got %+v", payload.Days)
	}

	// Verify in-memory cache entry for 2026 is NOT marked pending.
	hc.mu.Lock()
	cached2026, has2026 := hc.entries[2026]
	hc.mu.Unlock()
	if !has2026 || cached2026.pending || len(cached2026.entry.Days) == 0 {
		t.Fatalf("expected 2026 cached as non-pending builtin, got has=%v entry=%+v", has2026, cached2026)
	}

	// 2. Stale disk cache for year 2027 MUST be served instead of caching pending on upstream 404.
	disk2027Path := filepath.Join(dataDir, "holidays", "2027.json")
	if err := os.MkdirAll(filepath.Dir(disk2027Path), 0o755); err != nil {
		t.Fatalf("mkdir holidays: %v", err)
	}
	stale2027 := holidays.YearEntry{
		Year:      2027,
		Source:    "disk-seed",
		FetchedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), // old enough to trigger refresh attempt
		Days:      map[string]string{"2027-01-01": "off", "2027-01-02": "off"},
	}
	raw2027, _ := json.Marshal(stale2027)
	if err := os.WriteFile(disk2027Path, raw2027, 0o644); err != nil {
		t.Fatalf("write disk cache: %v", err)
	}

	resp2, err := ts.Client().Get(ts.URL + "/v1/holidays/2027")
	if err != nil {
		t.Fatalf("GET /v1/holidays/2027: %v", err)
	}
	defer resp2.Body.Close()
	var payload2 struct {
		Year    int               `json:"year"`
		Source  string            `json:"source"`
		Pending bool              `json:"pending"`
		Days    map[string]string `json:"days"`
	}
	if err := json.NewDecoder(resp2.Body).Decode(&payload2); err != nil {
		t.Fatalf("decode 2027 response: %v", err)
	}
	if payload2.Pending || payload2.Days["2027-01-01"] != "off" {
		t.Fatalf("expected stale disk cache served instead of pending on 404, got %+v", payload2)
	}

	// 3. Unknown future year (nowYear+1 when neither in builtin nor disk) still returns pending=true on 404.
	futureYear := time.Now().UTC().Year() + 2
	if futureYear <= 2027 {
		futureYear = 2028
	}
	resp3, err := ts.Client().Get(ts.URL + "/v1/holidays/" + strconvItoa(futureYear))
	if err != nil {
		t.Fatalf("GET /v1/holidays/%d: %v", futureYear, err)
	}
	defer resp3.Body.Close()
	var payload3 struct {
		Pending bool `json:"pending"`
	}
	if err := json.NewDecoder(resp3.Body).Decode(&payload3); err != nil {
		t.Fatalf("decode future year response: %v", err)
	}
	if !payload3.Pending {
		t.Fatalf("expected pending=true for unknown future year %d on upstream 404", futureYear)
	}
}

func TestWave39RelayHolidayCacheConcurrentInit(t *testing.T) {
	srv, err := NewServer(ServerConfig{SyncDataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	const workers = 16
	results := make([]*relayHolidayCache, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			results[idx] = srv.holidayCache()
		}(i)
	}
	wg.Wait()
	for i := 1; i < workers; i++ {
		if results[i] == nil || results[i] != results[0] {
			t.Fatalf("expected all goroutines to observe identical holidayCache instance")
		}
	}
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
