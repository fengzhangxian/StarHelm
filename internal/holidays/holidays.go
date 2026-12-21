package holidays

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"starhelm/internal/updater"
)

// KVKey is the shared kv_settings key storing dynamically fetched statutory holiday schedules.
const KVKey = "calendar_holidays_v1"

// YearEntry caches one calendar year's statutory off-days ("off") and makeup workdays ("work").
type YearEntry struct {
	Year      int               `json:"year"`
	Source    string            `json:"source,omitempty"`
	FetchedAt time.Time         `json:"fetchedAt"`
	Days      map[string]string `json:"days"` // "YYYY-MM-DD" -> "off" | "work"
}

// CacheDocument is persisted in kv_settings under KVKey and synced across hosts.
type CacheDocument struct {
	UpdatedAt time.Time            `json:"updatedAt"`
	Years     map[string]YearEntry `json:"years"` // "2027" -> YearEntry
}

// FetchOptions configures upstream sources for FetchYear.
type FetchOptions struct {
	RelayURL   string       // Optional StarHelm Relay base URL (tried first when non-empty)
	HTTPClient *http.Client // Optional custom client (primarily for tests)
	Sources    []SourceSpec // Optional custom source list override (primarily for tests)
}

// SourceSpec describes a single holiday API endpoint template.
type SourceSpec struct {
	Name        string
	URLTemplate string // contains %d for year
}

var ymdRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// BuiltinStatutoryDays returns the embedded offline 2025-2026 China State Council schedule.
func BuiltinStatutoryDays() map[string]string {
	m := make(map[string]string, 64)
	mark := func(kind string, dates ...string) {
		for _, d := range dates {
			m[d] = kind
		}
	}
	markRange := func(y, mo, d1, d2 int, kind string) {
		for d := d1; d <= d2; d++ {
			m[fmt.Sprintf("%04d-%02d-%02d", y, mo, d)] = kind
		}
	}
	// 2025 official State Council schedule
	mark("off", "2025-01-01")
	markRange(2025, 1, 28, 31, "off")
	markRange(2025, 2, 1, 4, "off")
	mark("work", "2025-01-26", "2025-02-08")
	markRange(2025, 4, 4, 6, "off")
	markRange(2025, 5, 1, 5, "off")
	mark("work", "2025-04-27")
	mark("off", "2025-05-31", "2025-06-01", "2025-06-02")
	markRange(2025, 10, 1, 8, "off")
	mark("work", "2025-09-28", "2025-10-11")

	// 2026 official State Council schedule
	markRange(2026, 1, 1, 3, "off")
	mark("work", "2026-01-04")
	markRange(2026, 2, 15, 23, "off")
	mark("work", "2026-02-14", "2026-02-28")
	markRange(2026, 4, 4, 6, "off")
	markRange(2026, 5, 1, 5, "off")
	mark("work", "2026-05-09")
	markRange(2026, 6, 19, 21, "off")
	markRange(2026, 9, 25, 27, "off")
	markRange(2026, 10, 1, 7, "off")
	mark("work", "2026-09-20", "2026-10-10")
	return m
}

// ParseCacheDocument parses a persisted CacheDocument JSON string safely.
func ParseCacheDocument(raw string) CacheDocument {
	var doc CacheDocument
	raw = strings.TrimSpace(raw)
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &doc)
	}
	if doc.Years == nil {
		doc.Years = make(map[string]YearEntry)
	}
	return doc
}

// EffectiveDays returns the merged statutory day map (built-in 2025-2026 + all valid cached years).
func EffectiveDays(doc *CacheDocument) map[string]string {
	out := BuiltinStatutoryDays()
	if doc == nil || len(doc.Years) == 0 {
		return out
	}
	for _, entry := range doc.Years {
		for d, kind := range entry.Days {
			d = strings.TrimSpace(d)
			if !ymdRe.MatchString(d) {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(kind)) {
			case "off", "rest":
				out[d] = "off"
			case "work":
				out[d] = "work"
			}
		}
	}
	return out
}

// ShouldRefreshYear decides whether year's cached entry should be refreshed at now.
func ShouldRefreshYear(year int, entry *YearEntry, now time.Time) bool {
	if year < 2020 || year > now.Year()+2 {
		return false
	}
	if entry == nil || entry.FetchedAt.IsZero() {
		return true
	}
	nowYear := now.Year()
	age := now.Sub(entry.FetchedAt)
	if year < nowYear {
		// Historical years don't change once populated.
		return len(entry.Days) == 0 && age >= 30*24*time.Hour
	}
	if year == nowYear {
		if len(entry.Days) == 0 {
			return age >= 24*time.Hour
		}
		return age >= 30*24*time.Hour
	}
	// Next year(s): State Council typically announces next year's schedule in Oct-Dec.
	if len(entry.Days) >= 5 {
		return age >= 30*24*time.Hour
	}
	if now.Month() >= time.October {
		return age >= 24*time.Hour
	}
	return age >= 7*24*time.Hour
}

// DefaultSources returns the ordered list of free public sources (plus optional StarHelm Relay cache first).
func DefaultSources(relayURL string) []SourceSpec {
	var out []SourceSpec
	if r := strings.TrimRight(strings.TrimSpace(relayURL), "/"); r != "" &&
		(strings.HasPrefix(strings.ToLower(r), "http://") || strings.HasPrefix(strings.ToLower(r), "https://")) {
		out = append(out, SourceSpec{
			Name:        "starhelm-relay",
			URLTemplate: r + "/v1/holidays/%d",
		})
	}
	out = append(out,
		SourceSpec{
			Name:        "holiday-cn-fastly",
			URLTemplate: "https://fastly.jsdelivr.net/gh/NateScarlet/holiday-cn@master/%d.json",
		},
		SourceSpec{
			Name:        "holiday-cn-jsdelivr",
			URLTemplate: "https://cdn.jsdelivr.net/gh/NateScarlet/holiday-cn@master/%d.json",
		},
		SourceSpec{
			Name:        "holiday-cn-github",
			URLTemplate: "https://raw.githubusercontent.com/NateScarlet/holiday-cn/master/%d.json",
		},
		SourceSpec{
			Name:        "timor-tech",
			URLTemplate: "https://timor.tech/api/holiday/year/%d",
		},
	)
	return out
}

// FetchYear queries configured holiday sources in priority order and returns parsed statutory days for year.
// If the year has not been officially published yet by all reachable sources (404 / empty), returns an empty
// YearEntry with ErrNotPublishedYet so callers can cache a negative hit cleanly.
var ErrNotPublishedYet = errors.New("holiday schedule not published yet")

var holidayHTTPClient = &http.Client{
	Timeout:   8 * time.Second,
	Transport: updater.NewProxyTransport(),
}

func FetchYear(ctx context.Context, year int, opts FetchOptions) (YearEntry, error) {
	if year < 2007 || year > 2100 {
		return YearEntry{}, fmt.Errorf("invalid holiday year: %d", year)
	}
	sources := opts.Sources
	if len(sources) == 0 {
		sources = DefaultSources(opts.RelayURL)
	}
	client := opts.HTTPClient
	if client == nil {
		client = holidayHTTPClient
	}

	var lastErr error
	sawNotPublished := false
	authoritativePending := false
	publicNotPublished := make(map[string]struct{})
	recordPublicNotPublished := func(src SourceSpec) {
		key := strings.TrimSpace(src.Name)
		if key == "" {
			key = strings.TrimSpace(src.URLTemplate)
		}
		publicNotPublished[key] = struct{}{}
	}
	for i, src := range sources {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if lastErr == nil {
				lastErr = ctxErr
			}
			break
		}
		perSource := 4 * time.Second
		if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				if lastErr == nil {
					lastErr = context.DeadlineExceeded
				}
				break
			}
			remainingSources := time.Duration(len(sources) - i)
			share := remaining / remainingSources
			if share < 2*time.Second {
				share = 2 * time.Second
			}
			if share > 4*time.Second {
				share = 4 * time.Second
			}
			if share > remaining {
				share = remaining
			}
			perSource = share
		}
		urlStr := fmt.Sprintf(src.URLTemplate, year)
		reqCtx, cancel := context.WithTimeout(ctx, perSource)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, urlStr, nil)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "StarHelm-HolidaySync/1.0")

		resp, err := client.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		_ = resp.Body.Close()
		cancel()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode == http.StatusNotFound {
			if src.Name == "starhelm-relay" {
				// Old relays without /v1/holidays/{year} return plain-text 404; only treat explicit JSON pending as not-published.
				if hasJSONPendingFlag(body) {
					sawNotPublished = true
					authoritativePending = true
				} else {
					lastErr = fmt.Errorf("%s status 404", src.Name)
				}
			} else {
				sawNotPublished = true
				recordPublicNotPublished(src)
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastErr = fmt.Errorf("%s status %d", src.Name, resp.StatusCode)
			continue
		}
		days, pending, pErr := ParseUpstreamPayload(year, body)
		if pErr != nil {
			lastErr = fmt.Errorf("%s parse: %w", src.Name, pErr)
			continue
		}
		if pending || len(days) == 0 {
			sawNotPublished = true
			if hasJSONPendingFlag(body) {
				authoritativePending = true
			}
			if src.Name != "starhelm-relay" {
				recordPublicNotPublished(src)
			}
			continue
		}
		return YearEntry{
			Year:      year,
			Source:    src.Name,
			FetchedAt: time.Now().UTC(),
			Days:      days,
		}, nil
	}
	publicNotPublishedCount := len(publicNotPublished)
	if authoritativePending || (sawNotPublished && lastErr == nil) || publicNotPublishedCount >= 2 {
		return YearEntry{
			Year:      year,
			Source:    "pending",
			FetchedAt: time.Now().UTC(),
			Days:      map[string]string{},
		}, ErrNotPublishedYet
	}
	if lastErr == nil {
		lastErr = errors.New("no holiday sources configured")
	}
	return YearEntry{}, lastErr
}

func hasJSONPendingFlag(body []byte) bool {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return false
	}
	rawPending, ok := root["pending"]
	if !ok {
		return false
	}
	var isPending bool
	return json.Unmarshal(rawPending, &isPending) == nil && isPending
}

// ParseUpstreamPayload parses holiday-cn JSON, StarHelm Relay JSON, or timor.tech JSON into "YYYY-MM-DD" -> "off"|"work".
func ParseUpstreamPayload(year int, body []byte) (map[string]string, bool, error) {
	yearPrefix := strconv.Itoa(year) + "-"
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, false, err
	}
	if len(root) == 0 {
		return nil, false, errors.New("empty json object")
	}

	// Format 0: StarHelm Relay / generic pending flag
	if rawPending, ok := root["pending"]; ok {
		var isPending bool
		if json.Unmarshal(rawPending, &isPending) == nil && isPending {
			return map[string]string{}, true, nil
		}
	}

	out := make(map[string]string, 40)

	// Format 1: NateScarlet/holiday-cn ({ "days": [ { "date": "2027-01-01", "isOffDay": true } ] })
	// or StarHelm Relay ({ "days": { "2027-01-01": "off" } })
	if rawDays, ok := root["days"]; ok && len(rawDays) > 0 {
		trimmed := strings.TrimSpace(string(rawDays))
		if strings.HasPrefix(trimmed, "[") {
			var arr []struct {
				Date     string `json:"date"`
				IsOffDay bool   `json:"isOffDay"`
			}
			if err := json.Unmarshal(rawDays, &arr); err != nil {
				return nil, false, err
			}
			for _, d := range arr {
				dt := strings.TrimSpace(d.Date)
				if !ymdRe.MatchString(dt) || !strings.HasPrefix(dt, yearPrefix) {
					continue
				}
				if d.IsOffDay {
					out[dt] = "off"
				} else {
					out[dt] = "work"
				}
			}
			return out, len(out) == 0, nil
		}
		if strings.HasPrefix(trimmed, "{") {
			var mp map[string]string
			if err := json.Unmarshal(rawDays, &mp); err != nil {
				return nil, false, err
			}
			for dt, kind := range mp {
				dt = strings.TrimSpace(dt)
				if !ymdRe.MatchString(dt) || !strings.HasPrefix(dt, yearPrefix) {
					continue
				}
				switch strings.ToLower(strings.TrimSpace(kind)) {
				case "off", "rest":
					out[dt] = "off"
				case "work":
					out[dt] = "work"
				}
			}
			return out, len(out) == 0, nil
		}
	}

	// Format 2: timor.tech ({ "code": 0, "holiday": { "01-01": { "holiday": true, "date": "2027-01-01" } } })
	if rawHol, ok := root["holiday"]; ok && len(rawHol) > 0 {
		if rawCode, hasCode := root["code"]; hasCode && len(rawCode) > 0 {
			var code *int
			if err := json.Unmarshal(rawCode, &code); err != nil {
				return nil, false, fmt.Errorf("invalid timor code: %w", err)
			}
			if code == nil {
				return nil, false, errors.New("invalid timor code: null")
			}
			if *code != 0 {
				return nil, false, fmt.Errorf("timor api error code %d", *code)
			}
		}
		var mp map[string]struct {
			Holiday bool   `json:"holiday"`
			Date    string `json:"date"`
		}
		if err := json.Unmarshal(rawHol, &mp); err != nil {
			return nil, false, err
		}
		for md, item := range mp {
			dt := strings.TrimSpace(item.Date)
			if dt == "" && len(md) == 5 && md[2] == '-' {
				dt = yearPrefix + md
			}
			if !ymdRe.MatchString(dt) || !strings.HasPrefix(dt, yearPrefix) {
				continue
			}
			if item.Holiday {
				out[dt] = "off"
			} else {
				out[dt] = "work"
			}
		}
		return out, len(out) == 0, nil
	}

	return nil, false, errors.New("unrecognized holiday payload format")
}

// RefreshDocument fetches missing or stale years in targetYears and returns the updated document & whether it changed.
func RefreshDocument(ctx context.Context, prev CacheDocument, targetYears []int, force bool, opts FetchOptions) (CacheDocument, bool, error) {
	now := time.Now().UTC()
	next := CacheDocument{
		UpdatedAt: prev.UpdatedAt,
		Years:     make(map[string]YearEntry, len(prev.Years)+len(targetYears)),
	}
	for k, v := range prev.Years {
		daysCopy := make(map[string]string, len(v.Days))
		for dk, dv := range v.Days {
			daysCopy[dk] = dv
		}
		v.Days = daysCopy
		next.Years[k] = v
	}

	changed := false
	var firstErr error
	for _, y := range targetYears {
		yk := strconv.Itoa(y)
		var existing *YearEntry
		if e, ok := next.Years[yk]; ok {
			cp := e
			existing = &cp
		}
		if !force && !ShouldRefreshYear(y, existing, now) {
			continue
		}
		entry, err := FetchYear(ctx, y, opts)
		if errors.Is(err, ErrNotPublishedYet) {
			// Record negative cache timestamp so we don't hammer upstream every startup,
			// but never wipe previously populated days for the same year!
			if existing == nil || len(existing.Days) == 0 {
				next.Years[yk] = entry
				next.UpdatedAt = now
				changed = true
			}
			continue
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if existing == nil || !equalStringMap(existing.Days, entry.Days) || existing.Source != entry.Source {
			changed = true
		}
		// Always bump FetchedAt so the cache TTL advances cleanly.
		next.Years[yk] = entry
		next.UpdatedAt = now
		if existing == nil || now.Sub(existing.FetchedAt) > time.Hour {
			changed = true
		}
	}
	return next, changed, firstErr
}

func equalStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
