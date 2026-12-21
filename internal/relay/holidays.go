package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"starhelm/internal/holidays"
)

type relayHolidayCacheEntry struct {
	entry     holidays.YearEntry
	pending   bool
	expiresAt time.Time
}

type relayHolidayCache struct {
	mu        sync.Mutex
	dataDir   string
	entries   map[int]relayHolidayCacheEntry
	inflight  map[int]*sync.Mutex
	fetchOpts holidays.FetchOptions // optional test override; empty in production
}

func newRelayHolidayCache(dataDir string) *relayHolidayCache {
	return &relayHolidayCache{
		dataDir:  strings.TrimSpace(dataDir),
		entries:  make(map[int]relayHolidayCacheEntry),
		inflight: make(map[int]*sync.Mutex),
	}
}

func (c *relayHolidayCache) lockForYear(year int) *sync.Mutex {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.inflight[year]
	if m == nil {
		m = &sync.Mutex{}
		c.inflight[year] = m
	}
	return m
}

func (c *relayHolidayCache) diskPath(year int) string {
	if c.dataDir == "" {
		return ""
	}
	return filepath.Join(c.dataDir, "holidays", strconv.Itoa(year)+".json")
}

func (c *relayHolidayCache) get(ctx context.Context, year int) (holidays.YearEntry, bool, error) {
	now := time.Now().UTC()
	c.mu.Lock()
	if hit, ok := c.entries[year]; ok && now.Before(hit.expiresAt) {
		c.mu.Unlock()
		return hit.entry, hit.pending, nil
	}
	c.mu.Unlock()

	ymu := c.lockForYear(year)
	ymu.Lock()
	defer ymu.Unlock()

	now = time.Now().UTC()
	c.mu.Lock()
	if hit, ok := c.entries[year]; ok && now.Before(hit.expiresAt) {
		c.mu.Unlock()
		return hit.entry, hit.pending, nil
	}
	c.mu.Unlock()

	// Check optional disk cache before calling upstream
	if dp := c.diskPath(year); dp != "" {
		if raw, err := os.ReadFile(dp); err == nil && len(raw) > 0 {
			var cached holidays.YearEntry
			if json.Unmarshal(raw, &cached) == nil && cached.Year == year && len(cached.Days) > 0 {
				if !holidays.ShouldRefreshYear(year, &cached, now) {
					ttl := 24 * time.Hour
					if year < now.Year() {
						ttl = 7 * 24 * time.Hour
					}
					c.mu.Lock()
					c.entries[year] = relayHolidayCacheEntry{entry: cached, pending: false, expiresAt: now.Add(ttl)}
					c.mu.Unlock()
					return cached, false, nil
				}
			}
		}
	}

	// Fetch directly from public upstreams (RelayURL intentionally empty to prevent self-recursion)
	entry, err := holidays.FetchYear(ctx, year, c.fetchOpts)
	if errors.Is(err, holidays.ErrNotPublishedYet) {
		// Before caching pending: true, fall back to any valid disk cache or built-in schedule
		// so known years (e.g. 2025-2026) are never poisoned as pending by upstream 404s.
		if dp := c.diskPath(year); dp != "" {
			if raw, rErr := os.ReadFile(dp); rErr == nil && len(raw) > 0 {
				var cached holidays.YearEntry
				if json.Unmarshal(raw, &cached) == nil && cached.Year == year && len(cached.Days) > 0 {
					c.mu.Lock()
					c.entries[year] = relayHolidayCacheEntry{entry: cached, pending: false, expiresAt: now.Add(6 * time.Hour)}
					c.mu.Unlock()
					return cached, false, nil
				}
			}
		}
		if builtin := filterYearDays(holidays.BuiltinStatutoryDays(), year); len(builtin) > 0 {
			fallback := holidays.YearEntry{Year: year, Source: "builtin", FetchedAt: now, Days: builtin}
			c.mu.Lock()
			c.entries[year] = relayHolidayCacheEntry{entry: fallback, pending: false, expiresAt: now.Add(6 * time.Hour)}
			c.mu.Unlock()
			return fallback, false, nil
		}
		c.mu.Lock()
		c.entries[year] = relayHolidayCacheEntry{
			entry:     entry,
			pending:   true,
			expiresAt: now.Add(6 * time.Hour),
		}
		c.mu.Unlock()
		return entry, true, nil
	}
	if err != nil {
		// Fall back to stale disk cache or built-in 2025-2026 if upstream temporarily fails
		if dp := c.diskPath(year); dp != "" {
			if raw, rErr := os.ReadFile(dp); rErr == nil && len(raw) > 0 {
				var cached holidays.YearEntry
				if json.Unmarshal(raw, &cached) == nil && cached.Year == year && len(cached.Days) > 0 {
					return cached, false, nil
				}
			}
		}
		builtin := filterYearDays(holidays.BuiltinStatutoryDays(), year)
		if len(builtin) > 0 {
			return holidays.YearEntry{Year: year, Source: "builtin", FetchedAt: now, Days: builtin}, false, nil
		}
		return holidays.YearEntry{}, false, err
	}

	ttl := 24 * time.Hour
	if year < now.Year() {
		ttl = 7 * 24 * time.Hour
	}
	c.mu.Lock()
	c.entries[year] = relayHolidayCacheEntry{entry: entry, pending: false, expiresAt: now.Add(ttl)}
	c.mu.Unlock()

	if dp := c.diskPath(year); dp != "" {
		if b, mErr := json.Marshal(entry); mErr == nil {
			_ = os.MkdirAll(filepath.Dir(dp), 0o755)
			_ = atomicWriteFile(dp, b, 0o644)
		}
	}
	return entry, false, nil
}

func filterYearDays(all map[string]string, year int) map[string]string {
	prefix := strconv.Itoa(year) + "-"
	out := make(map[string]string)
	for k, v := range all {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out
}

func (s *Server) holidayCache() *relayHolidayCache {
	s.mu.RLock()
	hc := s.holidays
	s.mu.RUnlock()
	if hc != nil {
		return hc
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.holidays == nil {
		s.holidays = newRelayHolidayCache(s.cfg.SyncDataDir)
	}
	return s.holidays
}

// handleHolidays serves GET /v1/holidays/{year} as a public, cached, zero-key holiday proxy
// so corporate/offline-proxy StarHelm desktops can fetch Chinese statutory schedules directly from their Relay.
func (s *Server) handleHolidays(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ip := clientIP(r)
	if !s.routesRL.Allow(ip, s.nowFn().UnixMilli()) {
		http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
		return
	}
	yearStr := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/holidays/"), "/")
	yearStr = strings.TrimSuffix(yearStr, ".json")
	year, err := strconv.Atoi(yearStr)
	nowYear := time.Now().UTC().Year()
	if err != nil || year < 2020 || year > nowYear+2 {
		http.Error(w, "invalid year", http.StatusBadRequest)
		return
	}
	hc := s.holidayCache()
	hCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	entry, pending, fErr := hc.get(hCtx, year)
	if fErr != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"year":  year,
			"error": fErr.Error(),
		})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if pending {
		w.Header().Set("Cache-Control", "public, max-age=3600")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"year":      year,
		"source":    entry.Source,
		"fetchedAt": entry.FetchedAt,
		"pending":   pending,
		"days":      entry.Days,
	})
}
