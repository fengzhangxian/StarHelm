package mailbox

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// WebDAVMailbox implements SyncMailbox over any standard WebDAV server (Jianguoyun, Nextcloud, NAS, Alist).
// Includes automatic recursive MKCOL, PROPFIND XML parsing, CAS capability detection, and 429 exponential backoff.
type WebDAVMailbox struct {
	baseURL    string
	spaceRoot  string
	username   string
	password   string
	httpClient *http.Client

	casSupported             atomic.Bool
	casProbed                atomic.Bool
	depthInfinityUnsupported atomic.Bool
	probeMu                  sync.Mutex

	mkcolMu   sync.Mutex
	knownDirs map[string]bool
}

// NewWebDAVMailbox creates a WebDAVMailbox scoped to /spaces/<spaceId> under baseURL.
func NewWebDAVMailbox(baseURL, spaceID, username, password string) *WebDAVMailbox {
	w := &WebDAVMailbox{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		spaceRoot:  "spaces/" + strings.TrimSpace(spaceID),
		username:   username,
		password:   password,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		knownDirs:  make(map[string]bool),
	}
	w.casSupported.Store(true)
	return w
}

// SetSupportsCAS allows tests or probed configs to override CAS support explicitly.
func (w *WebDAVMailbox) SetSupportsCAS(ok bool) {
	w.casSupported.Store(ok)
	w.casProbed.Store(true)
}

func (w *WebDAVMailbox) SupportsCAS() bool {
	return w.casSupported.Load()
}

// ProbeCAS tests whether the WebDAV server honors If-None-Match / If-Match conditional PUTs.
func (w *WebDAVMailbox) ProbeCAS(ctx context.Context) bool {
	if w.casProbed.Load() {
		return w.casSupported.Load()
	}
	w.probeMu.Lock()
	defer w.probeMu.Unlock()
	if w.casProbed.Load() {
		return w.casSupported.Load()
	}
	probeKey := ".cas_probe_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	_, rawServerETag, err := w.putRawWithMeta(ctx, probeKey, []byte("1"), "", false)
	if err != nil {
		return w.casSupported.Load()
	}
	defer func() { _ = w.Delete(ctx, probeKey, "") }()

	// Server must both emit an actual ETag header AND reject If-None-Match: * with 412.
	_, _, err2 := w.putRawWithMeta(ctx, probeKey, []byte("2"), "", true)
	supported := err2 == ErrPreconditionFailed && rawServerETag != ""
	w.casSupported.Store(supported)
	w.casProbed.Store(true)
	return supported
}

func (w *WebDAVMailbox) fullURL(rel string) string {
	rel = strings.TrimLeft(strings.TrimSpace(rel), "/")
	full := w.spaceRoot
	if rel != "" {
		full = full + "/" + rel
	}
	parts := strings.Split(full, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return w.baseURL + "/" + strings.Join(parts, "/")
}

const (
	maxWebDAVResponseBytes = 32 * 1024 * 1024
	webdavBFSWorkers       = 6
)

func normalizeWebDAVETag(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `W/"`) && strings.HasSuffix(s, `"`) && len(s) >= 4 {
		return s
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func formatWebDAVIfMatch(etag string) string {
	s := strings.TrimSpace(etag)
	if s == "" {
		return ""
	}
	if s == "*" {
		return "*"
	}
	if strings.HasPrefix(s, `W/"`) && strings.HasSuffix(s, `"`) && len(s) >= 4 {
		return s
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s
	}
	return `"` + s + `"`
}

func (w *WebDAVMailbox) doWithBackoff(ctx context.Context, buildReq func() (*http.Request, error)) (*http.Response, []byte, error) {
	backoff := 300 * time.Millisecond
	for attempt := 0; attempt < 4; attempt++ {
		req, err := buildReq()
		if err != nil {
			return nil, nil, err
		}
		if w.username != "" || w.password != "" {
			req.SetBasicAuth(w.username, w.password)
		}
		resp, err := w.httpClient.Do(req)
		if err != nil {
			return nil, nil, err
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxWebDAVResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, nil, readErr
		}
		if len(raw) > maxWebDAVResponseBytes {
			return nil, nil, fmt.Errorf("webdav response body exceeds %d byte limit", maxWebDAVResponseBytes)
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			if attempt == 3 {
				return resp, raw, ErrRateLimited
			}
			wait := backoff
			if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
				if sec, pErr := strconv.Atoi(ra); pErr == nil && sec > 0 && sec <= 30 {
					wait = time.Duration(sec) * time.Second
				}
			}
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(wait):
			}
			backoff *= 2
			continue
		}
		return resp, raw, nil
	}
	return nil, nil, ErrRateLimited
}

func (w *WebDAVMailbox) ensureDir(ctx context.Context, relDir string) error {
	relDir = strings.Trim(relDir, "/")
	segments := strings.Split(w.spaceRoot, "/")
	if relDir != "" {
		segments = append(segments, strings.Split(relDir, "/")...)
	}
	cur := ""
	for _, seg := range segments {
		if seg == "" {
			continue
		}
		if cur == "" {
			cur = seg
		} else {
			cur = cur + "/" + seg
		}
		w.mkcolMu.Lock()
		known := w.knownDirs[cur]
		w.mkcolMu.Unlock()
		if known {
			continue
		}
		parts := strings.Split(cur, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		dirURL := w.baseURL + "/" + strings.Join(parts, "/") + "/"
		resp, raw, err := w.doWithBackoff(ctx, func() (*http.Request, error) {
			return http.NewRequestWithContext(ctx, "MKCOL", dirURL, nil)
		})
		if err != nil {
			return err
		}
		// 201 Created, 405 Method Not Allowed (already exists), 301/200 are all fine.
		if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusMovedPermanently {
			w.mkcolMu.Lock()
			w.knownDirs[cur] = true
			w.mkcolMu.Unlock()
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("%w: webdav MKCOL %s (%d) %s", ErrForbidden, cur, resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return fmt.Errorf("webdav MKCOL %s failed (%d)", cur, resp.StatusCode)
	}
	return nil
}

func (w *WebDAVMailbox) invalidateKnownDir(relDir string) {
	relDir = strings.Trim(relDir, "/")
	segments := strings.Split(w.spaceRoot, "/")
	if relDir != "" {
		segments = append(segments, strings.Split(relDir, "/")...)
	}
	w.mkcolMu.Lock()
	cur := ""
	for _, seg := range segments {
		if seg == "" {
			continue
		}
		if cur == "" {
			cur = seg
		} else {
			cur = cur + "/" + seg
		}
		delete(w.knownDirs, cur)
	}
	w.mkcolMu.Unlock()
}

type davMultistatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href     string        `xml:"href"`
	Propstat []davPropstat `xml:"propstat"`
}

type davPropstat struct {
	Prop   davProp `xml:"prop"`
	Status string  `xml:"status"`
}

type davProp struct {
	ResourceType  davResourceType `xml:"resourcetype"`
	ContentLength string          `xml:"getcontentlength"`
	ETag          string          `xml:"getetag"`
	LastModified  string          `xml:"getlastmodified"`
}

type davResourceType struct {
	Collection *struct{} `xml:"collection"`
}

func (w *WebDAVMailbox) propfindOnce(ctx context.Context, targetURL, depth string) (*davMultistatus, int, []byte, error) {
	const propBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:getcontentlength/><d:getetag/><d:getlastmodified/></d:prop></d:propfind>`
	resp, raw, err := w.doWithBackoff(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, "PROPFIND", targetURL, strings.NewReader(propBody))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Depth", depth)
		req.Header.Set("Content-Type", "application/xml; charset=utf-8")
		return req, nil
	})
	if err != nil {
		return nil, 0, nil, err
	}
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, raw, nil
	}
	var ms davMultistatus
	if err := xml.Unmarshal(raw, &ms); err != nil {
		return nil, resp.StatusCode, raw, fmt.Errorf("webdav parse multistatus: %w", err)
	}
	return &ms, resp.StatusCode, raw, nil
}

func (w *WebDAVMailbox) List(ctx context.Context, prefix string) ([]MailboxObject, error) {
	baseParsed, err := url.Parse(w.baseURL)
	if err != nil {
		return nil, fmt.Errorf("webdav invalid baseURL: %w", err)
	}
	basePath := strings.TrimRight(baseParsed.Path, "/") + "/" + w.spaceRoot + "/"
	p := strings.Trim(strings.TrimSpace(prefix), "/")
	targetURL := w.fullURL(p)
	if !strings.HasSuffix(targetURL, "/") {
		targetURL += "/"
	}

	parseResponses := func(ms *davMultistatus, currentDir string) (files []MailboxObject, subdirs []string) {
		for _, r := range ms.Responses {
			isDir := false
			var sz int64
			var etag string
			var mod time.Time
			for _, ps := range r.Propstat {
				if !strings.Contains(ps.Status, "200") {
					continue
				}
				if ps.Prop.ResourceType.Collection != nil {
					isDir = true
				}
				if rawLen := strings.TrimSpace(ps.Prop.ContentLength); rawLen != "" {
					if parsed, pErr := strconv.ParseInt(rawLen, 10, 64); pErr == nil && parsed > 0 {
						sz = parsed
					}
				}
				if e := normalizeWebDAVETag(ps.Prop.ETag); e != "" {
					etag = e
				}
				if ps.Prop.LastModified != "" {
					if t, tErr := http.ParseTime(ps.Prop.LastModified); tErr == nil && !t.IsZero() {
						mod = t.UTC()
					}
				}
			}
			href := r.Href
			if u, uErr := url.Parse(href); uErr == nil {
				href = u.Path
			}
			if decoded, dErr := url.PathUnescape(href); dErr == nil {
				href = decoded
			}
			idx := strings.Index(href, basePath)
			if idx < 0 {
				continue
			}
			relKey := strings.Trim(href[idx+len(basePath):], "/")
			prefixMatch := p == "" || relKey == p || strings.HasPrefix(relKey, p+"/")
			if isDir {
				if relKey != "" && relKey != currentDir && prefixMatch {
					subdirs = append(subdirs, relKey)
				}
				continue
			}
			if relKey == "" {
				continue
			}
			if !prefixMatch {
				continue
			}
			files = append(files, MailboxObject{
				Key:     relKey,
				ETag:    etag,
				Size:    sz,
				ModTime: mod,
			})
		}
		return files, subdirs
	}

	var ms *davMultistatus
	var status int
	var raw []byte
	useDepth1 := w.depthInfinityUnsupported.Load()
	probingDepth1 := false
	if !useDepth1 {
		ms, status, raw, err = w.propfindOnce(ctx, targetURL, "infinity")
		if err != nil {
			return nil, err
		}
		if status == http.StatusNotFound {
			return nil, nil
		}
		if status == http.StatusUnauthorized {
			return nil, fmt.Errorf("%w: webdav PROPFIND %s (%d) %s", ErrForbidden, p, status, strings.TrimSpace(string(raw)))
		}
		if ms == nil && (status == http.StatusForbidden || status == http.StatusBadRequest || status == http.StatusNotImplemented) {
			// Do not flip depthInfinityUnsupported until a Depth: 1 fallback probe actually succeeds
			// (207/200/404), so an auth/permission 403 does not permanently disable Depth: infinity.
			useDepth1 = true
			probingDepth1 = true
		}
	}

	var out []MailboxObject
	if ms != nil {
		files, _ := parseResponses(ms, p)
		out = files
	} else if useDepth1 {
		// Fallback for WebDAV servers (e.g. Nextcloud/Nginx/Apache) that forbid Depth: infinity.
		// Traverse level-by-level with a bounded 6-worker pool and fail closed if maxDirs is exceeded.
		frontier := []string{p}
		visited := map[string]bool{p: true}
		seenFiles := map[string]bool{}
		const maxDirs = 512
		type dirScanResult struct {
			files   []MailboxObject
			subdirs []string
		}
		for len(frontier) > 0 {
			levelRes := make([]dirScanResult, len(frontier))
			workers := webdavBFSWorkers
			if workers > len(frontier) {
				workers = len(frontier)
			}
			bfsCtx, bfsCancel := context.WithCancel(ctx)
			var nextIdx atomic.Int64
			var errOnce sync.Once
			var firstErr error
			setErr := func(e error) {
				errOnce.Do(func() {
					firstErr = e
					bfsCancel()
				})
			}
			var wg sync.WaitGroup
			wg.Add(workers)
			for wi := 0; wi < workers; wi++ {
				go func() {
					defer wg.Done()
					for {
						idx := int(nextIdx.Add(1) - 1)
						if idx >= len(frontier) || bfsCtx.Err() != nil {
							return
						}
						curDir := frontier[idx]
						dirURL := w.fullURL(curDir)
						if !strings.HasSuffix(dirURL, "/") {
							dirURL += "/"
						}
						dms, dStatus, dRaw, dErr := w.propfindOnce(bfsCtx, dirURL, "1")
						if dErr != nil {
							setErr(dErr)
							return
						}
						if dStatus == http.StatusNotFound {
							if probingDepth1 {
								w.depthInfinityUnsupported.Store(true)
							}
							continue
						}
						if dms == nil {
							if dStatus == http.StatusUnauthorized || dStatus == http.StatusForbidden {
								setErr(fmt.Errorf("%w: webdav PROPFIND(depth=1) %s (%d) %s", ErrForbidden, curDir, dStatus, strings.TrimSpace(string(dRaw))))
								return
							}
							setErr(fmt.Errorf("webdav PROPFIND(depth=1) %s (%d): %s", curDir, dStatus, strings.TrimSpace(string(dRaw))))
							return
						}
						if probingDepth1 {
							w.depthInfinityUnsupported.Store(true)
						}
						files, subdirs := parseResponses(dms, curDir)
						levelRes[idx] = dirScanResult{files: files, subdirs: subdirs}
					}
				}()
			}
			wg.Wait()
			bfsCancel()
			if firstErr != nil {
				return nil, firstErr
			}

			var nextFrontier []string
			for _, res := range levelRes {
				for _, f := range res.files {
					if !seenFiles[f.Key] {
						seenFiles[f.Key] = true
						out = append(out, f)
					}
				}
				for _, sd := range res.subdirs {
					if visited[sd] {
						continue
					}
					if len(visited) >= maxDirs {
						return nil, fmt.Errorf("webdav PROPFIND(depth=1) %s: directory limit (%d) exceeded", p, maxDirs)
					}
					visited[sd] = true
					nextFrontier = append(nextFrontier, sd)
				}
			}
			frontier = nextFrontier
		}
	} else {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return nil, fmt.Errorf("%w: webdav PROPFIND %s (%d) %s", ErrForbidden, p, status, strings.TrimSpace(string(raw)))
		}
		return nil, fmt.Errorf("webdav PROPFIND %s (%d): %s", p, status, strings.TrimSpace(string(raw)))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (w *WebDAVMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	u := w.fullURL(key)
	resp, raw, err := w.doWithBackoff(ctx, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	})
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", ErrNotFound
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, "", fmt.Errorf("%w: webdav GET %s (%d) %s", ErrForbidden, key, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("webdav GET %s (%d)", key, resp.StatusCode)
	}
	return raw, normalizeWebDAVETag(resp.Header.Get("ETag")), nil
}

func (w *WebDAVMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	return w.putRaw(ctx, key, data, "", false)
}

func (w *WebDAVMailbox) PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (string, error) {
	return w.putRaw(ctx, key, data, expectedETag, true)
}

func (w *WebDAVMailbox) putRaw(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool) (string, error) {
	etag, _, err := w.putRawWithMeta(ctx, key, data, expectedETag, checkCAS)
	return etag, err
}

func (w *WebDAVMailbox) putRawWithMeta(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool) (string, string, error) {
	k := strings.TrimLeft(strings.TrimSpace(key), "/")
	dir := path.Dir(k)
	if dir == "." {
		dir = ""
	}
	u := w.fullURL(k)
	for attempt := 0; attempt < 2; attempt++ {
		if err := w.ensureDir(ctx, dir); err != nil {
			return "", "", err
		}
		resp, raw, err := w.doWithBackoff(ctx, func() (*http.Request, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, bytes.NewReader(data))
			if err != nil {
				return nil, err
			}
			req.Header.Set("Content-Type", "application/octet-stream")
			if checkCAS {
				if expectedETag == "" {
					req.Header.Set("If-None-Match", "*")
				} else {
					req.Header.Set("If-Match", formatWebDAVIfMatch(expectedETag))
				}
			}
			return req, nil
		})
		if err != nil {
			return "", "", err
		}
		if resp.StatusCode == http.StatusConflict && attempt == 0 {
			w.invalidateKnownDir(dir)
			continue
		}
		switch resp.StatusCode {
		case http.StatusOK, http.StatusCreated, http.StatusNoContent:
			rawETag := normalizeWebDAVETag(resp.Header.Get("ETag"))
			etag := rawETag
			if etag == "" {
				etag = computeETag(data)
			}
			return etag, rawETag, nil
		case http.StatusPreconditionFailed:
			return "", "", ErrPreconditionFailed
		case http.StatusInsufficientStorage:
			return "", "", ErrQuotaExceeded
		case http.StatusForbidden, http.StatusUnauthorized:
			return "", "", fmt.Errorf("%w: webdav (%d) %s", ErrForbidden, resp.StatusCode, strings.TrimSpace(string(raw)))
		default:
			return "", "", fmt.Errorf("webdav PUT %s (%d): %s", k, resp.StatusCode, strings.TrimSpace(string(raw)))
		}
	}
	return "", "", fmt.Errorf("webdav PUT %s (409): conflict after directory re-create", k)
}

func (w *WebDAVMailbox) Delete(ctx context.Context, key string, expectedETag string) error {
	u := w.fullURL(key)
	resp, raw, err := w.doWithBackoff(ctx, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
		if err != nil {
			return nil, err
		}
		if expectedETag != "" && w.casSupported.Load() {
			req.Header.Set("If-Match", formatWebDAVIfMatch(expectedETag))
		}
		return req, nil
	})
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode == http.StatusPreconditionFailed {
		return ErrPreconditionFailed
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: webdav DELETE %s (%d) %s", ErrForbidden, key, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return fmt.Errorf("webdav DELETE %s (%d): %s", key, resp.StatusCode, strings.TrimSpace(string(raw)))
}
