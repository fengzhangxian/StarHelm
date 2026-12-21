package sources

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

var (
	htmlImgTagRe      = regexp.MustCompile(`(?is)<img\b[^>]*>`)
	htmlAttrSrcRe     = regexp.MustCompile(`(?is)\bsrc\s*=\s*["']([^"']+)["']`)
	htmlAttrAltRe     = regexp.MustCompile(`(?is)\balt\s*=\s*["']([^"']*)["']`)
	htmlAttrFileRe    = regexp.MustCompile(`(?is)\bdata-(?:file-id|attachment-id|id)\s*=\s*["']([^"']+)["']`)
	mdImgRe           = regexp.MustCompile(`!\[([^\]]*)\]\(((?:[^()\s]+|\([^()\s]*\))+)(?:\s+"[^"]*")?\)`)
	mdLinkRe          = regexp.MustCompile(`(?:^|[^!])\[([^\]]+)\]\((https?://(?:[^()\s]+|\([^()\s]*\))+)\)`)
	dtMediaRefRe      = regexp.MustCompile(`\[([^\]]*)\]\(\s*(mediaId|fileId)\s*=\s*([^)\s]+)\s*\)`)
	dtPlainFileRefRe  = regexp.MustCompile(`\[(?:文件|附件)\]\s+([^\r\n]+?)\s+fileId[:：=]\s*([A-Za-z0-9@$_=+/\-.]+)`)
	dtPlainMediaRefRe = regexp.MustCompile(`\[(图片|视频|语音)(?:消息)?\]\s*(?:([^\r\n]*?)\s+)?mediaId[:：=]\s*([A-Za-z0-9@$_=+/\-.]+)`)
	yxFileIDInURL     = regexp.MustCompile(`(?i)(?:fileIdentifier=|fileId=|/files/|/attachments/)([a-f0-9]{16,64}|\d{5,16})`)
	imgExtSet         = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".bmp": true, ".svg": true, ".heic": true, ".heif": true, ".tif": true, ".tiff": true, ".ico": true, ".avif": true}
	fileExtSet        = map[string]bool{
		".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
		".html": true, ".htm": true, ".rtf": true, ".wps": true, ".et": true, ".dps": true, ".ofd": true,
		".pages": true, ".numbers": true, ".key": true, ".sketch": true, ".fig": true, ".xmind": true, ".drawio": true,
		".csv": true, ".txt": true, ".md": true, ".log": true, ".json": true, ".xml": true, ".yaml": true, ".yml": true,
		".sql": true, ".har": true, ".pcap": true, ".proto": true, ".eml": true, ".msg": true,
		".py": true, ".go": true, ".java": true, ".js": true, ".ts": true, ".css": true, ".sh": true, ".bat": true, ".ps1": true,
		".zip": true, ".rar": true, ".7z": true, ".tar": true, ".gz": true,
		".mp4": true, ".mov": true, ".mkv": true, ".avi": true, ".webm": true, ".m4v": true, ".flv": true, ".wmv": true,
		".mp3": true, ".wav": true, ".m4a": true, ".amr": true, ".ogg": true, ".aac": true, ".flac": true,
		".apk": true, ".ipa": true, ".dmg": true,
	}
	mediaBlockedV4Prefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),          // RFC 1122 "this network"
		netip.MustParsePrefix("100.64.0.0/10"),      // RFC 6598 CGNAT / shared address space
		netip.MustParsePrefix("240.0.0.0/4"),        // RFC 1112 reserved for future use
		netip.MustParsePrefix("255.255.255.255/32"), // RFC 919 limited broadcast
	}
	mediaBlockedV6Prefixes = []netip.Prefix{
		netip.MustParsePrefix("64:ff9b::/96"),   // RFC 6052 NAT64 well-known prefix
		netip.MustParsePrefix("64:ff9b:1::/48"), // RFC 8215 NAT64 local-use prefix
		netip.MustParsePrefix("2001::/32"),      // RFC 4380 Teredo tunneling
		netip.MustParsePrefix("100::/64"),       // RFC 6666 discard-only address block
		netip.MustParsePrefix("::/96"),          // RFC 4291 deprecated IPv4-compatible IPv6
		netip.MustParsePrefix("2002::/16"),      // RFC 3056 6to4
	}

	errBlockedMediaTarget = errors.New("附件目标地址被安全策略拦截（禁止访问本机回环、私网、链路本地、云元数据、组播或未指定地址）")

	// allowPrivateMediaDownloadsForTest allows package-internal tests using httptest.NewServer
	// to opt in cleanly via t.Cleanup while production defaults remain fail-closed.
	allowPrivateMediaDownloadsForTest atomic.Bool

	mediaHTTPClient = &http.Client{
		Timeout: 25 * time.Second,
		Transport: &http.Transport{
			DialContext:         mediaSafeDialContext,
			MaxIdleConns:        32,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     60 * time.Second,
		},
		CheckRedirect: mediaCheckRedirect,
	}

	mediaPruneMu      sync.Mutex
	mediaPruneLastRun = map[string]time.Time{}
)

const (
	mediaPruneInterval = 30 * time.Minute
	mediaPruneMaxBytes = 500 * 1024 * 1024 // 500 MB cap
	mediaPruneMaxAge   = 30 * 24 * time.Hour
)

// pruneMediaDirLazy runs bounded eviction on mediaDir at most once every 30 minutes
// so downloaded media storage cannot grow unboundedly over long uptime.
func pruneMediaDirLazy(mediaDir string) {
	dir := filepath.Clean(strings.TrimSpace(mediaDir))
	if dir == "" || dir == "." {
		return
	}
	now := time.Now()
	mediaPruneMu.Lock()
	if last, ok := mediaPruneLastRun[dir]; ok && now.Sub(last) < mediaPruneInterval {
		mediaPruneMu.Unlock()
		return
	}
	if len(mediaPruneLastRun) > 512 {
		clear(mediaPruneLastRun)
	}
	mediaPruneLastRun[dir] = now
	mediaPruneMu.Unlock()
	_ = pruneMediaDir(dir, mediaPruneMaxBytes, mediaPruneMaxAge, now)
}

func pruneMediaDir(mediaDir string, maxBytes int64, maxAge time.Duration, now time.Time) int {
	type mediaFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []mediaFile
	var totalBytes int64
	cutoff := now.Add(-maxAge)
	recentGuard := now.Add(-time.Minute)

	_ = filepath.WalkDir(mediaDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		low := strings.ToLower(d.Name())
		if strings.HasPrefix(d.Name(), ".") || strings.HasSuffix(low, ".tmp") || strings.HasSuffix(low, ".part") {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil || info.IsDir() {
			return nil
		}
		files = append(files, mediaFile{
			path:    p,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		totalBytes += info.Size()
		return nil
	})

	if len(files) == 0 {
		return 0
	}
	removed := 0
	kept := files[:0]
	// Pass 1: evict files older than maxAge.
	for _, f := range files {
		if maxAge > 0 && f.modTime.Before(cutoff) {
			if os.Remove(f.path) == nil {
				totalBytes -= f.size
				removed++
				continue
			}
		}
		kept = append(kept, f)
	}
	// Pass 2: if still above maxBytes, evict oldest files first (preserving files modified in last minute).
	if maxBytes > 0 && totalBytes > maxBytes {
		sort.Slice(kept, func(i, j int) bool {
			return kept[i].modTime.Before(kept[j].modTime)
		})
		for _, f := range kept {
			if totalBytes <= maxBytes {
				break
			}
			if !f.modTime.Before(recentGuard) {
				continue
			}
			if os.Remove(f.path) == nil {
				totalBytes -= f.size
				removed++
			}
		}
	}
	return removed
}

// ExtractYunxiaoFileID extracts a Yunxiao fileIdentifier / fileId / attachmentId from an embedded URL.
func ExtractYunxiaoFileID(rawURL string) string {
	if m := yxFileIDInURL.FindStringSubmatch(strings.TrimSpace(rawURL)); len(m) > 1 {
		return m[1]
	}
	return ""
}

// IsYunxiaoAuthGateURL reports whether rawURL is a browser-cookie-gated Yunxiao proxy endpoint (requires MCP file URL resolution).
func IsYunxiaoAuthGateURL(rawURL string) bool {
	l := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.Contains(l, "devops.aliyun.com/projex/api/workitem/file/url") || strings.Contains(l, "fileidentifier=")
}

// IsImageMedia reports whether a filename, suffix, or mimeType represents a viewable image.
func IsImageMedia(name, mimeType string) bool {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if strings.HasPrefix(mt, "image/") {
		return true
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	return imgExtSet[ext]
}

// ExtractEmbeddedMedia parses HTML <img> tags and Markdown image/file links out of raw task descriptions
// BEFORE HTML stripping so screenshots & files embedded in Yunxiao/Dida/DingTalk descriptions are preserved.
func ExtractEmbeddedMedia(rawDesc, source string) []domain.SourceMedia {
	s := strings.TrimSpace(rawDesc)
	if s == "" {
		return nil
	}
	// Unwrap Yunxiao JSON {"htmlValue": "...", "markdown": "..."} first
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		var obj map[string]any
		if json.Unmarshal([]byte(s), &obj) == nil {
			for _, k := range []string{"htmlValue", "markdown", "value", "content", "text"} {
				if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
					s = v
					break
				}
			}
		}
	}

	var out []domain.SourceMedia
	seen := map[string]bool{}
	add := func(m domain.SourceMedia) {
		key := m.RemoteID + "|" + m.RemoteURL + "|" + m.LocalPath
		if key == "||" || seen[key] {
			return
		}
		seen[key] = true
		if m.ID == "" {
			m.ID = fmt.Sprintf("sm_%s_%d", source, len(out)+1)
		}
		if m.Name == "" {
			m.Name = guessMediaName(m.RemoteURL, m.Kind, len(out)+1)
		}
		if m.MimeType == "" {
			m.MimeType = mime.TypeByExtension(strings.ToLower(filepath.Ext(m.Name)))
		}
		if m.Kind == "" {
			if IsImageMedia(m.Name, m.MimeType) {
				m.Kind = "image"
			} else {
				m.Kind = "file"
			}
		}
		m.Source = source
		m.Inline = true
		out = append(out, m)
	}

	// 1. HTML <img> tags
	for _, tag := range htmlImgTagRe.FindAllString(s, -1) {
		srcM := htmlAttrSrcRe.FindStringSubmatch(tag)
		fileM := htmlAttrFileRe.FindStringSubmatch(tag)
		altM := htmlAttrAltRe.FindStringSubmatch(tag)
		srcURL := ""
		if len(srcM) > 1 {
			srcURL = strings.TrimSpace(srcM[1])
		}
		remoteID := ""
		if len(fileM) > 1 {
			remoteID = strings.TrimSpace(fileM[1])
		}
		if remoteID == "" && srcURL != "" {
			if idM := yxFileIDInURL.FindStringSubmatch(srcURL); len(idM) > 1 {
				remoteID = idM[1]
			}
		}
		if srcURL == "" && remoteID == "" {
			continue
		}
		name := ""
		if len(altM) > 1 {
			name = strings.TrimSpace(altM[1])
		}
		if name == "" || !strings.Contains(name, ".") {
			name = guessMediaName(srcURL, "image", len(out)+1)
		}
		add(domain.SourceMedia{
			Name:      name,
			Kind:      "image",
			RemoteID:  remoteID,
			RemoteURL: srcURL,
		})
	}

	// 2. Markdown ![alt](url_or_path)
	for _, m := range mdImgRe.FindAllStringSubmatch(s, -1) {
		if len(m) < 3 {
			continue
		}
		alt := strings.TrimSpace(m[1])
		ref := strings.TrimSpace(m[2])
		if ref == "" {
			continue
		}
		remoteID := ""
		if idM := yxFileIDInURL.FindStringSubmatch(ref); len(idM) > 1 {
			remoteID = idM[1]
		}
		name := alt
		if name == "" || !strings.Contains(name, ".") {
			name = guessMediaName(ref, "image", len(out)+1)
		}
		add(domain.SourceMedia{
			Name:      name,
			Kind:      "image",
			RemoteID:  remoteID,
			RemoteURL: ref,
		})
	}

	// 3. Markdown file links [doc.pdf](https://...)
	for _, m := range mdLinkRe.FindAllStringSubmatch(s, -1) {
		if len(m) < 3 {
			continue
		}
		label := strings.TrimSpace(m[1])
		href := strings.TrimSpace(m[2])
		extLabel := strings.ToLower(filepath.Ext(label))
		extHref := strings.ToLower(filepath.Ext(stripQuery(href)))
		isImg := imgExtSet[extLabel] || imgExtSet[extHref]
		isFile := fileExtSet[extLabel] || fileExtSet[extHref]
		if !isImg && !isFile {
			continue
		}
		kind := "file"
		if isImg {
			kind = "image"
		}
		name := label
		if extLabel == "" && extHref != "" {
			name = guessMediaName(href, kind, len(out)+1)
		}
		add(domain.SourceMedia{
			Name:      name,
			Kind:      kind,
			RemoteURL: href,
		})
	}

	return out
}

func stableMediaID(prefix, key string) string {
	h := sha1.Sum([]byte(strings.ToLower(strings.TrimSpace(key))))
	return prefix + "_" + hex.EncodeToString(h[:5])
}

// StableMediaID returns a deterministic media record ID for prefix+key so stubs and downloads coalesce cleanly.
func StableMediaID(prefix, key string) string {
	return stableMediaID(prefix, key)
}

func decodeDingTalkMediaB64(s string) ([]byte, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 16 {
		return nil, false
	}
	norm := strings.NewReplacer("-", "+", "_", "/").Replace(s)
	if pad := len(norm) % 4; pad != 0 {
		norm += strings.Repeat("=", 4-pad)
	}
	b, err := base64.StdEncoding.DecodeString(norm)
	if err != nil || len(b) < 17 {
		return nil, false
	}
	return b, true
}

// CanonicalDingTalkMediaKey normalizes DingTalk's dual image mediaId encodings (`$iw...` TLV form and
// `@lQ...` legacy form) to their shared 17-byte OSS object key (`0xb0...`) so the same image is never
// emitted, downloaded, or displayed twice.
func CanonicalDingTalkMediaKey(resID string) string {
	clean := strings.TrimRight(strings.TrimSpace(resID), ".,;。，；)]")
	if clean == "" {
		return ""
	}
	if strings.HasPrefix(clean, "@") {
		if b, ok := decodeDingTalkMediaB64(clean[1:]); ok && len(b) >= 17 && b[len(b)-17] == 0xb0 {
			return "dtimg:" + hex.EncodeToString(b[len(b)-17:])
		}
	} else if strings.HasPrefix(clean, "$") {
		if b, ok := decodeDingTalkMediaB64(clean[1:]); ok && len(b) >= 18 {
			for i := 0; i+18 <= len(b); i++ {
				if b[i] == 0x06 && b[i+1] == 0xb0 {
					return "dtimg:" + hex.EncodeToString(b[i+1:i+18])
				}
			}
		}
	}
	return strings.ToLower(clean)
}

func isPlaceholderMediaName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return low == "" || low == "inline-image.png" || low == "dingtalk-file" || low == "attachment.bin" || low == "image.png"
}

// MergeSourceMedia merges newly discovered remote/local media into an existing list while preserving
// downloaded LocalPaths, owning RemoteCID/RemoteMsgID, real filenames, and deduplicating across LocalPath & RemoteID.
func MergeSourceMedia(existing, incoming []domain.SourceMedia) []domain.SourceMedia {
	if len(incoming) == 0 {
		return existing
	}
	normLoc := func(p string) string {
		if strings.TrimSpace(p) == "" {
			return ""
		}
		return strings.ToLower(filepath.Clean(p))
	}
	mediaKey := func(m domain.SourceMedia) string {
		if m.RemoteID != "" {
			return "rid:" + CanonicalDingTalkMediaKey(m.RemoteID)
		}
		if lp := normLoc(m.LocalPath); lp != "" {
			return "loc:" + lp
		}
		if m.RemoteURL != "" {
			return "url:" + stripQuery(m.RemoteURL)
		}
		return "name:" + m.Name
	}

	byKey := map[string]domain.SourceMedia{}
	locToKey := map[string]string{}
	order := []string{}

	mergePair := func(prev, cur domain.SourceMedia) domain.SourceMedia {
		out := cur
		if prev.ID != "" && (out.ID == "" || strings.HasPrefix(out.ID, "dt_m_") || strings.HasPrefix(out.ID, "inl_") || strings.HasPrefix(out.ID, "dt_on_")) {
			out.ID = prev.ID
		}
		if isPlaceholderMediaName(out.Name) && !isPlaceholderMediaName(prev.Name) {
			out.Name = prev.Name
		}
		if out.Kind == "" && prev.Kind != "" {
			out.Kind = prev.Kind
		} else if prev.Kind == "image" && out.Kind == "file" && isPlaceholderMediaName(cur.Name) {
			out.Kind = prev.Kind
		}
		if out.MimeType == "" && prev.MimeType != "" {
			out.MimeType = prev.MimeType
		}
		if out.SizeBytes == 0 && prev.SizeBytes > 0 {
			out.SizeBytes = prev.SizeBytes
		}
		if out.Source == "" && prev.Source != "" {
			out.Source = prev.Source
		}
		if out.RemoteID == "" && prev.RemoteID != "" {
			out.RemoteID = prev.RemoteID
		}
		if out.RemoteURL == "" && prev.RemoteURL != "" {
			out.RemoteURL = prev.RemoteURL
		}
		if out.RemoteCID == "" && prev.RemoteCID != "" {
			out.RemoteCID = prev.RemoteCID
		}
		if out.RemoteMsgID == "" && prev.RemoteMsgID != "" {
			out.RemoteMsgID = prev.RemoteMsgID
		}
		if out.LocalPath == "" && prev.LocalPath != "" {
			out.LocalPath = prev.LocalPath
		}
		if strings.TrimSpace(out.BlobSHA256) == "" && strings.TrimSpace(prev.BlobSHA256) != "" {
			out.BlobSHA256 = strings.TrimSpace(prev.BlobSHA256)
		}
		if out.PreviewURL == "" && prev.PreviewURL != "" {
			out.PreviewURL = prev.PreviewURL
		}
		if prev.Inline || cur.Inline {
			out.Inline = true
		}
		return out
	}

	findExistingKey := func(m domain.SourceMedia) string {
		k := mediaKey(m)
		if _, ok := byKey[k]; ok {
			return k
		}
		if lp := normLoc(m.LocalPath); lp != "" {
			if ek, ok := locToKey[lp]; ok {
				return ek
			}
			// Also match a disk-scanned file (RemoteID == "") whose basename contains an existing entry's stripped RemoteID
			if m.RemoteID == "" {
				base := filepath.Base(m.LocalPath)
				for ek, prev := range byKey {
					cleanRid := strings.TrimLeft(prev.RemoteID, "@$")
					if len(cleanRid) >= 12 && strings.Contains(base, cleanRid) {
						return ek
					}
				}
			}
		}
		// Or an incoming entry with RemoteID matching an existing disk-only entry's basename
		if cleanRid := strings.TrimLeft(m.RemoteID, "@$"); len(cleanRid) >= 12 {
			for ek, prev := range byKey {
				if prev.RemoteID == "" && prev.LocalPath != "" && strings.Contains(filepath.Base(prev.LocalPath), cleanRid) {
					return ek
				}
			}
		}
		return ""
	}

	addOrMerge := func(m domain.SourceMedia) {
		if ek := findExistingKey(m); ek != "" {
			merged := mergePair(byKey[ek], m)
			newK := mediaKey(merged)
			if newK != ek {
				delete(byKey, ek)
				for i, ok := range order {
					if ok == ek {
						order[i] = newK
						break
					}
				}
			}
			byKey[newK] = merged
			if lp := normLoc(merged.LocalPath); lp != "" {
				locToKey[lp] = newK
			}
			return
		}
		k := mediaKey(m)
		order = append(order, k)
		byKey[k] = m
		if lp := normLoc(m.LocalPath); lp != "" {
			locToKey[lp] = k
		}
	}

	for _, m := range existing {
		addOrMerge(m)
	}
	for _, m := range incoming {
		addOrMerge(m)
	}
	out := make([]domain.SourceMedia, 0, len(order))
	for i, k := range order {
		m, ok := byKey[k]
		if !ok {
			continue
		}
		if m.ID == "" {
			m.ID = stableMediaID("sm", fmt.Sprintf("%s:%d", k, i))
		}
		out = append(out, m)
	}
	return out
}

// ResolveYunxiaoFileURL fetches a fresh temporary OSS download URL from Yunxiao via `yunxiao__get_workitem_file`.
func ResolveYunxiaoFileURL(ctx context.Context, cfg domain.AppSettings, task domain.Task, fileID string) (downloadURL, fileName string, err error) {
	if task.SourceOrgID == "" || task.ExternalID == "" || strings.TrimSpace(fileID) == "" {
		return "", "", errors.New("缺少云效组织 ID、工作项 ID 或文件 ID")
	}
	ep := resolveYunxiaoEndpoint(cfg)
	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)
	raw, err := client.CallTool(ctx, "yunxiao__get_workitem_file", map[string]any{
		"organizationId": task.SourceOrgID,
		"workitemId":     task.ExternalID,
		"id":             strings.TrimSpace(fileID),
	})
	if err != nil {
		return "", "", fmt.Errorf("获取云效文件下载地址失败: %w", err)
	}
	objs := decodeJSONObjects(raw, "file", "attachment", "data", "result")
	for _, m := range objs {
		u := strAny(m["url"], m["downloadUrl"], m["downloadURL"], m["fileUrl"])
		n := strAny(m["fileName"], m["name"])
		if u != "" {
			return u, n, nil
		}
	}
	return "", "", errors.New("云效未返回有效的文件下载地址")
}

// ExtractDingTalkAnchor parses `dingtalk:<cid>:<msgId>` from a task's DingTalkAnchor, ExternalID, or Description.
func ExtractDingTalkAnchor(task domain.Task) (cid, msgID string) {
	for _, s := range []string{task.DingTalkAnchor, task.ExternalID, task.Description} {
		idx := strings.Index(s, "dingtalk:")
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(s[idx+len("dingtalk:"):])
		if fields := strings.Fields(rest); len(fields) > 0 {
			rest = fields[0]
		}
		parts := strings.SplitN(rest, ":", 2)
		if len(parts) >= 1 && strings.TrimSpace(parts[0]) != "" {
			c := strings.TrimSpace(parts[0])
			m := ""
			if len(parts) == 2 {
				m = strings.TrimSpace(parts[1])
			}
			if cid == "" {
				cid = c
			}
			if msgID == "" && m != "" {
				msgID = m
			}
			if cid != "" && msgID != "" {
				return cid, msgID
			}
		}
	}
	return cid, msgID
}

// DingTalkMediaRef represents an embedded DingTalk image, video, audio, or file reference in message text.
type DingTalkMediaRef struct {
	Label      string
	IDType     string // "mediaId" | "fileId"
	ResourceID string
	Kind       string // "image" | "video" | "audio" | "file"
}

func inferDingTalkMediaKind(lbl, idType string) string {
	lowLbl := strings.ToLower(strings.TrimSpace(lbl))
	if strings.Contains(lbl, "视频") || strings.Contains(lowLbl, "video") ||
		strings.HasSuffix(lowLbl, ".mp4") || strings.HasSuffix(lowLbl, ".mov") || strings.HasSuffix(lowLbl, ".mkv") ||
		strings.HasSuffix(lowLbl, ".avi") || strings.HasSuffix(lowLbl, ".webm") || strings.HasSuffix(lowLbl, ".m4v") ||
		strings.HasSuffix(lowLbl, ".flv") || strings.HasSuffix(lowLbl, ".wmv") {
		return "video"
	}
	if strings.Contains(lbl, "语音") || strings.Contains(lowLbl, "audio") || strings.Contains(lowLbl, "voice") ||
		strings.HasSuffix(lowLbl, ".mp3") || strings.HasSuffix(lowLbl, ".wav") || strings.HasSuffix(lowLbl, ".m4a") ||
		strings.HasSuffix(lowLbl, ".amr") || strings.HasSuffix(lowLbl, ".ogg") || strings.HasSuffix(lowLbl, ".aac") ||
		strings.HasSuffix(lowLbl, ".flac") {
		return "audio"
	}
	if (idType == "mediaId" && (strings.Contains(lbl, "图片") || strings.Contains(lowLbl, "image") || strings.Contains(lowLbl, "img"))) || IsImageMedia(lbl, "") {
		return "image"
	}
	return "file"
}

// ExtractDingTalkMediaRefs finds all `[label](mediaId=...)`, `[label](fileId=...)`, `[文件] name fileId: ...`,
// and `[图片|视频|语音] ... mediaId: ...` tokens embedded in DingTalk text.
func ExtractDingTalkMediaRefs(text string) []DingTalkMediaRef {
	seen := map[string]bool{}
	var out []DingTalkMediaRef
	add := func(lbl, idType, resID string) {
		lbl = strings.TrimSpace(lbl)
		resID = strings.TrimRight(strings.TrimSpace(resID), ".,;。，；)]")
		canon := CanonicalDingTalkMediaKey(resID)
		if resID == "" || canon == "" || seen[canon] {
			return
		}
		seen[canon] = true
		out = append(out, DingTalkMediaRef{
			Label:      lbl,
			IDType:     idType,
			ResourceID: resID,
			Kind:       inferDingTalkMediaKind(lbl, idType),
		})
	}
	for _, m := range dtMediaRefRe.FindAllStringSubmatch(text, -1) {
		if len(m) >= 4 {
			add(m[1], strings.TrimSpace(m[2]), m[3])
		}
	}
	for _, m := range dtPlainFileRefRe.FindAllStringSubmatch(text, -1) {
		if len(m) >= 3 {
			add(m[1], "fileId", m[2])
		}
	}
	for _, m := range dtPlainMediaRefRe.FindAllStringSubmatch(text, -1) {
		if len(m) >= 4 {
			lbl := strings.TrimSpace(m[2])
			if lbl == "" {
				lbl = m[1] + "消息"
			}
			add(lbl, "mediaId", m[3])
		}
	}
	return out
}

// ExtractDingTalkMediaIDs finds all `mediaId=...` / `fileId=...` resource IDs embedded in DingTalk text.
func ExtractDingTalkMediaIDs(text string) []string {
	refs := ExtractDingTalkMediaRefs(text)
	if len(refs) == 0 {
		return nil
	}
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.ResourceID)
	}
	return out
}

// StripDingTalkMediaTokens removes embedded DingTalk media/file tokens whose CanonicalDingTalkMediaKey is
// in dropCanonKeys OR already appeared earlier in text (deduplicating dual `$iw...` / `@lQ...` tokens and
// preventing LLM-copied duplicate images from entering progress notes or context sections).
func StripDingTalkMediaTokens(text string, dropCanonKeys map[string]bool) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	if !strings.Contains(text, "mediaId") && !strings.Contains(text, "fileId") {
		return text
	}
	seen := map[string]bool{}
	for k, v := range dropCanonKeys {
		if v && strings.TrimSpace(k) != "" {
			seen[k] = true
		}
	}
	shouldDrop := func(resID string) bool {
		canon := CanonicalDingTalkMediaKey(resID)
		if canon == "" {
			return false
		}
		if seen[canon] {
			return true
		}
		seen[canon] = true
		return false
	}
	out := dtMediaRefRe.ReplaceAllStringFunc(text, func(tok string) string {
		m := dtMediaRefRe.FindStringSubmatch(tok)
		if len(m) >= 4 && shouldDrop(m[3]) {
			return ""
		}
		return tok
	})
	out = dtPlainFileRefRe.ReplaceAllStringFunc(out, func(tok string) string {
		m := dtPlainFileRefRe.FindStringSubmatch(tok)
		if len(m) >= 3 && shouldDrop(m[2]) {
			return ""
		}
		return tok
	})
	out = dtPlainMediaRefRe.ReplaceAllStringFunc(out, func(tok string) string {
		m := dtPlainMediaRefRe.FindStringSubmatch(tok)
		if len(m) >= 4 && shouldDrop(m[3]) {
			return ""
		}
		return tok
	})
	// Collapse redundant spaces/empty lines left behind by removed tokens while preserving paragraph structure.
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	cleaned := make([]string, 0, len(lines))
	prevBlank := false
	for _, ln := range lines {
		tr := strings.TrimSpace(ln)
		if tr == "" {
			if !prevBlank && len(cleaned) > 0 {
				cleaned = append(cleaned, "")
				prevBlank = true
			}
			continue
		}
		cleaned = append(cleaned, strings.Join(strings.Fields(tr), " "))
		prevBlank = false
	}
	return strings.TrimSpace(strings.Join(cleaned, "\n"))
}

// DownloadDingTalkMediaResource downloads a single DingTalk image/video/file resource by mediaId/fileId via
// `dws chat +messages-resource-download` into mediaDir (reusing already-downloaded disk cache in <1ms).
func DownloadDingTalkMediaResource(ctx context.Context, cfg domain.AppSettings, task domain.Task, resourceID, explicitType, mediaDir string) (localPath, fileName string, sizeBytes int64, mimeType string, err error) {
	return DownloadDingTalkMediaResourceWithMsg(ctx, cfg, task, resourceID, explicitType, "", "", mediaDir)
}

func detectFileMime(fullPath string) string {
	ext := strings.ToLower(filepath.Ext(fullPath))
	if ext != "" {
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	if n > 0 {
		return http.DetectContentType(buf[:n])
	}
	return ""
}

func snapshotDirFiles(dir string) map[string]time.Time {
	out := map[string]time.Time{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, iErr := d.Info(); iErr == nil && info.Size() > 0 {
			out[p] = info.ModTime()
		}
		return nil
	})
	return out
}

// DownloadDingTalkMediaResourceWithMsg downloads a DingTalk resource using an explicit conversation/message anchor when available
// (crucial for follow-up progress messages or preceding context messages whose messageId differs from the original task anchor).
func DownloadDingTalkMediaResourceWithMsg(ctx context.Context, cfg domain.AppSettings, task domain.Task, resourceID, explicitType, overrideCID, overrideMsgID, mediaDir string) (localPath, fileName string, sizeBytes int64, mimeType string, err error) {
	resourceID = strings.TrimSpace(resourceID)
	if resourceID == "" {
		return "", "", 0, "", errors.New("缺少钉钉媒体资源 ID")
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		return "", "", 0, "", err
	}
	targetCanon := CanonicalDingTalkMediaKey(resourceID)
	// Fast cache hit 1: check if task.SourceMedia already tracks a valid LocalPath for this resourceID or its canonical key (handles $iw vs @lQ dual encodings & fileId original filenames!)
	for _, sm := range task.SourceMedia {
		if (sm.RemoteID == resourceID || (targetCanon != "" && CanonicalDingTalkMediaKey(sm.RemoteID) == targetCanon)) && sm.LocalPath != "" {
			if info, sErr := os.Stat(sm.LocalPath); sErr == nil && info.Size() > 0 {
				name := filepath.Base(sm.LocalPath)
				return sm.LocalPath, name, info.Size(), detectFileMime(sm.LocalPath), nil
			}
		}
	}
	cleanKey := strings.TrimLeft(resourceID, "@$")
	// Fast cache hit 2: recursive scan in mediaDir (includes legacy ./downloads subfolder) for filename matching cleanKey
	if cleanKey != "" && len(cleanKey) >= 10 {
		var hitPath string
		_ = filepath.WalkDir(mediaDir, func(p string, d os.DirEntry, wErr error) error {
			if wErr != nil || d.IsDir() || hitPath != "" {
				return nil
			}
			if strings.Contains(d.Name(), cleanKey) {
				if info, sErr := d.Info(); sErr == nil && info.Size() > 0 {
					hitPath = p
				}
			}
			return nil
		})
		if hitPath != "" {
			info, _ := os.Stat(hitPath)
			name := filepath.Base(hitPath)
			return hitPath, name, info.Size(), detectFileMime(hitPath), nil
		}
	}

	st := ProbeDWSCached(ctx, cfg)
	if !st.Ready || st.Path == "" {
		return "", "", 0, "", errors.New("本机 dws CLI 未就绪，无法提取钉钉文件或图片")
	}
	anchorCID, anchorMsgID := ExtractDingTalkAnchor(task)
	cid, msgID := anchorCID, anchorMsgID
	// Also recover owning RemoteCID/RemoteMsgID from task.SourceMedia if present (canonical-key aware)
	for _, sm := range task.SourceMedia {
		if sm.RemoteID == resourceID || (targetCanon != "" && CanonicalDingTalkMediaKey(sm.RemoteID) == targetCanon) {
			if sm.RemoteCID != "" {
				cid = sm.RemoteCID
			}
			if sm.RemoteMsgID != "" {
				msgID = sm.RemoteMsgID
			}
			break
		}
	}
	if strings.TrimSpace(overrideCID) != "" {
		cid = strings.TrimSpace(overrideCID)
	}
	if strings.TrimSpace(overrideMsgID) != "" {
		msgID = strings.TrimSpace(overrideMsgID)
	}

	resType := strings.TrimSpace(explicitType)
	if resType == "" {
		resType = "mediaId"
		var lowBuf strings.Builder
		lowBuf.WriteString(task.Description)
		lowBuf.WriteByte('\n')
		lowBuf.WriteString(task.LatestProgress)
		for _, c := range task.Comments {
			lowBuf.WriteByte('\n')
			lowBuf.WriteString(c.Content)
		}
		lowAll := strings.ToLower(lowBuf.String())
		lowID := strings.ToLower(resourceID)
		if !strings.HasPrefix(resourceID, "@") && !strings.HasPrefix(resourceID, "$") &&
			(strings.Contains(lowAll, "fileid="+lowID) || strings.Contains(lowAll, "fileid: "+lowID) || strings.Contains(lowAll, "fileid:"+lowID) || strings.Contains(lowAll, "fileid："+lowID)) {
			resType = "fileId"
		}
	}
	runOnce := func(tryResID, tryType, tryCID, tryMsgID string) (string, string, int64, string, []byte, error) {
		beforeFiles := snapshotDirFiles(mediaDir)
		args := []string{
			"chat", "+messages-resource-download",
			"--resource-id", tryResID,
			"--type", tryType,
			"--output", ".",
			"--overwrite",
			"-f", "json",
		}
		if tryMsgID != "" {
			args = append(args, "--message-id", tryMsgID)
		}
		if tryCID != "" {
			args = append(args, "--open-conversation-id", tryCID)
		}

		dCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, cmdErr := sysutil.RunHiddenCombinedOutput(dCtx, st.Path, args, mediaDir, nil)

		var relPath string
		if blob := extractJSONBlob(out); len(blob) > 0 {
			var obj map[string]any
			if json.Unmarshal(blob, &obj) == nil {
				relPath = strings.TrimSpace(strAny(obj["localPath"], obj["path"], obj["filePath"], obj["outputPath"], obj["savedPath"], obj["file"]))
				if relPath == "" {
					if dataObj := asMap(obj["data"]); dataObj != nil {
						relPath = strings.TrimSpace(strAny(dataObj["localPath"], dataObj["path"], dataObj["filePath"], dataObj["outputPath"], dataObj["savedPath"], dataObj["file"]))
					}
				}
			}
		}
		if relPath != "" {
			full := relPath
			if !filepath.IsAbs(full) {
				full = filepath.Join(mediaDir, relPath)
			}
			if info, sErr := os.Stat(full); sErr == nil && info.Size() > 0 {
				name := filepath.Base(full)
				return full, name, info.Size(), detectFileMime(full), out, nil
			}
		}
		// Fallback 1: recursive scan for freshly downloaded file matching cleanKey
		var matchedPath string
		if cleanKey != "" && len(cleanKey) >= 10 {
			_ = filepath.WalkDir(mediaDir, func(p string, d os.DirEntry, wErr error) error {
				if wErr != nil || d.IsDir() || matchedPath != "" {
					return nil
				}
				if strings.Contains(d.Name(), cleanKey) {
					if info, sErr := d.Info(); sErr == nil && info.Size() > 0 {
						matchedPath = p
					}
				}
				return nil
			})
		}
		// Fallback 2: detect newly created/updated file in mediaDir (handles fileId downloads saved under original filename!)
		if matchedPath == "" {
			afterFiles := snapshotDirFiles(mediaDir)
			var newestTime time.Time
			for p, mt := range afterFiles {
				prevMT, existed := beforeFiles[p]
				if !existed || mt.After(prevMT) {
					if mt.After(newestTime) {
						newestTime = mt
						matchedPath = p
					}
				}
			}
		}
		if matchedPath != "" {
			if info, sErr := os.Stat(matchedPath); sErr == nil && info.Size() > 0 {
				name := filepath.Base(matchedPath)
				return matchedPath, name, info.Size(), detectFileMime(matchedPath), out, nil
			}
		}
		return "", "", 0, "", out, cmdErr
	}

	parseDownloadedFile := func(out []byte, beforeFiles map[string]time.Time) (string, string, int64, string) {
		var relPath string
		if blob := extractJSONBlob(out); len(blob) > 0 {
			var obj map[string]any
			if json.Unmarshal(blob, &obj) == nil {
				relPath = strings.TrimSpace(strAny(obj["output"], obj["localPath"], obj["path"], obj["filePath"], obj["outputPath"], obj["savedPath"], obj["file"]))
				if relPath == "" {
					if dataObj := asMap(obj["data"]); dataObj != nil {
						relPath = strings.TrimSpace(strAny(dataObj["output"], dataObj["localPath"], dataObj["path"], dataObj["filePath"], dataObj["outputPath"], dataObj["savedPath"], dataObj["file"]))
					}
				}
			}
		}
		if relPath != "" {
			full := relPath
			if !filepath.IsAbs(full) {
				full = filepath.Join(mediaDir, relPath)
			}
			if info, sErr := os.Stat(full); sErr == nil && info.Size() > 0 {
				return full, filepath.Base(full), info.Size(), detectFileMime(full)
			}
		}
		var matchedPath string
		if cleanKey != "" && len(cleanKey) >= 10 {
			_ = filepath.WalkDir(mediaDir, func(p string, d os.DirEntry, wErr error) error {
				if wErr != nil || d.IsDir() || matchedPath != "" {
					return nil
				}
				if strings.Contains(d.Name(), cleanKey) {
					if info, sErr := d.Info(); sErr == nil && info.Size() > 0 {
						matchedPath = p
					}
				}
				return nil
			})
		}
		if matchedPath == "" {
			afterFiles := snapshotDirFiles(mediaDir)
			var newestTime time.Time
			for p, mt := range afterFiles {
				prevMT, existed := beforeFiles[p]
				if !existed || mt.After(prevMT) {
					if mt.After(newestTime) {
						newestTime = mt
						matchedPath = p
					}
				}
			}
		}
		if matchedPath != "" {
			if info, sErr := os.Stat(matchedPath); sErr == nil && info.Size() > 0 {
				return matchedPath, filepath.Base(matchedPath), info.Size(), detectFileMime(matchedPath)
			}
		}
		return "", "", 0, ""
	}

	// Atomic fallback (`dws chat message download-media`): works for merged forwarded chat records where the inner DM
	// messageId/cid is inaccessible ("no permission" / "未找到精确匹配的源消息 ID"), by authorizing via the outer group messageId + cid!
	runAtomicDownloadMedia := func(tryResID, tryCID, tryMsgID string) (string, string, int64, string, []byte, error) {
		if tryResID == "" || tryCID == "" || tryMsgID == "" {
			return "", "", 0, "", nil, nil
		}
		beforeFiles := snapshotDirFiles(mediaDir)
		args := []string{
			"chat", "message", "download-media",
			"--type", "mediaId",
			"--resource-id", tryResID,
			"--message-id", tryMsgID,
			"--open-conversation-id", tryCID,
			"--output", ".",
			"-f", "json",
		}
		dCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		out, cErr := sysutil.RunHiddenCombinedOutput(dCtx, st.Path, args, mediaDir, nil)
		if fp, fn, sz, mt := parseDownloadedFile(out, beforeFiles); fp != "" {
			return fp, fn, sz, mt, out, nil
		}
		return "", "", 0, "", out, cErr
	}

	var preResolvedHit dtResourceOwnerHit
	if resType == "mediaId" && msgID == "" && cid != "" {
		preResolvedHit = resolveDingTalkResourceOwnerFromHistory(ctx, st.Path, cid, resourceID, task)
		if preResolvedHit.MsgID != "" {
			msgID = preResolvedHit.MsgID
			if preResolvedHit.ResourceID != "" {
				resourceID = preResolvedHit.ResourceID
			}
			if preResolvedHit.ResType != "" {
				resType = preResolvedHit.ResType
			}
		}
	}
	if resType == "mediaId" && msgID == "" {
		return "", "", 0, "", errors.New("缺少钉钉消息锚点（messageId），无法下载媒体文件")
	}

	fullPath, fileName, sz, mt, out, cmdErr := runOnce(resourceID, resType, cid, msgID)
	if fullPath != "" {
		return fullPath, fileName, sz, mt, nil
	}

	// Self-heal: when a stored media stub has a stale/mismatched messageId OR belongs to a merged forwarded chat record
	// (`forwarded` inner DM), dws returns exit status 3 ("未找到精确匹配的源消息 ID" / "不属于指定消息" / "缺少可验证资源元数据").
	// Automatically resolve the true owner & outer container messageId from history, and fall back to atomic `chat message download-media`!
	if cid != "" {
		outStr := string(out)
		needRelocate := strings.Contains(outStr, "不属于指定消息") ||
			strings.Contains(outStr, "缺少可验证资源元数据") ||
			strings.Contains(outStr, "未找到精确匹配的源消息") ||
			strings.Contains(outStr, "no permission") ||
			strings.Contains(outStr, `"code": 3`) ||
			strings.Contains(outStr, `"code":3`)
		if needRelocate {
			hit := preResolvedHit
			if hit.MsgID == "" && hit.OuterMsgID == "" {
				hit = resolveDingTalkResourceOwnerFromHistory(ctx, st.Path, cid, resourceID, task)
			}
			retryRes := resourceID
			if hit.ResourceID != "" {
				retryRes = hit.ResourceID
			}
			retryType := resType
			if hit.ResType != "" {
				retryType = hit.ResType
			}
			if hit.MsgID != "" && (hit.MsgID != msgID || retryRes != resourceID) {
				if fp2, fn2, sz2, mt2, out2, err2 := runOnce(retryRes, retryType, cid, hit.MsgID); fp2 != "" {
					return fp2, fn2, sz2, mt2, nil
				} else if err2 != nil {
					out, cmdErr = out2, err2
				}
			}
			if retryType == "mediaId" {
				// Try atomic `chat message download-media` with outer forwarded container msgId (and task anchor msgId / current msgId)
				tried := map[string]bool{}
				candidates := []struct{ mid, rid string }{
					{hit.OuterMsgID, retryRes},
					{hit.OuterMsgID, resourceID},
					{anchorMsgID, retryRes},
					{msgID, retryRes},
				}
				for _, cand := range candidates {
					if cand.mid == "" || cand.rid == "" {
						continue
					}
					key := cand.mid + "|" + cand.rid
					if tried[key] {
						continue
					}
					tried[key] = true
					if fp3, fn3, sz3, mt3, _, _ := runAtomicDownloadMedia(cand.rid, cid, cand.mid); fp3 != "" {
						return fp3, fn3, sz3, mt3, nil
					}
				}
			}
		}
	}

	if cmdErr != nil {
		detail := truncate(strings.TrimSpace(string(out)), 200)
		if detail != "" {
			return "", "", 0, "", fmt.Errorf("提取钉钉资源失败: %w (%s)", cmdErr, detail)
		}
		return "", "", 0, "", fmt.Errorf("提取钉钉资源失败: %w", cmdErr)
	}
	return "", "", 0, "", errors.New("未找到下载后的钉钉文件")
}

type dtResourceOwnerHit struct {
	MsgID      string
	OuterMsgID string // enclosing group messageId (essential for merged forwarded chat records!)
	ResourceID string
	ResType    string
}

type dtConvOwnerCacheEntry struct {
	FetchedAt time.Time
	ByExact   map[string]dtResourceOwnerHit
	ByClean   map[string]dtResourceOwnerHit
}

const (
	dtMediaOwnerCacheTTL        = 10 * time.Minute
	dtMediaOwnerCacheMaxEntries = 64
)

var (
	dtMediaOwnerCacheMu sync.Mutex
	dtMediaOwnerCache   = map[string]dtConvOwnerCacheEntry{}
)

func pruneDTMediaOwnerCacheLocked(now time.Time) {
	for k, ent := range dtMediaOwnerCache {
		if now.Sub(ent.FetchedAt) >= dtMediaOwnerCacheTTL {
			delete(dtMediaOwnerCache, k)
		}
	}
	for len(dtMediaOwnerCache) > dtMediaOwnerCacheMaxEntries {
		var oldestKey string
		var oldestAt time.Time
		for k, ent := range dtMediaOwnerCache {
			if oldestKey == "" || ent.FetchedAt.Before(oldestAt) {
				oldestKey = k
				oldestAt = ent.FetchedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(dtMediaOwnerCache, oldestKey)
	}
}

func putDTMediaOwnerCache(cid string, ent dtConvOwnerCacheEntry) {
	if cid == "" {
		return
	}
	now := time.Now()
	if ent.FetchedAt.IsZero() {
		ent.FetchedAt = now
	}
	dtMediaOwnerCacheMu.Lock()
	dtMediaOwnerCache[cid] = ent
	pruneDTMediaOwnerCacheLocked(now)
	dtMediaOwnerCacheMu.Unlock()
}

func indexDingTalkOwnerMessages(objs []map[string]any, exact map[string]dtResourceOwnerHit, clean map[string]dtResourceOwnerHit) {
	put := func(rid, mid, outerMID, rType string) {
		rid = strings.TrimSpace(rid)
		mid = strings.TrimSpace(mid)
		outerMID = strings.TrimSpace(outerMID)
		if rid == "" || (mid == "" && outerMID == "") {
			return
		}
		if mid == "" {
			mid = outerMID
		}
		if outerMID == "" {
			outerMID = mid
		}
		hit := dtResourceOwnerHit{MsgID: mid, OuterMsgID: outerMID, ResourceID: rid, ResType: strings.TrimSpace(rType)}
		if _, ok := exact[rid]; !ok {
			exact[rid] = hit
		}
		ck := strings.TrimLeft(rid, "@$")
		if ck != "" {
			if _, ok := clean[ck]; !ok {
				clean[ck] = hit
			}
		}
		if canon := CanonicalDingTalkMediaKey(rid); canon != "" {
			if _, ok := clean[canon]; !ok {
				clean[canon] = hit
			}
		}
	}
	indexRefs := func(arr []any, outerMID, defaultMID string) {
		for _, item := range arr {
			rm := asMap(item)
			if rm == nil {
				continue
			}
			rid := strings.TrimSpace(strAny(rm["resourceId"], rm["id"], rm["mediaId"], rm["fileId"]))
			rType := strings.TrimSpace(strAny(rm["resourceIdType"], rm["type"]))
			ownerMID := defaultMID
			if dl := asMap(rm["download"]); dl != nil {
				if argsMap := asMap(dl["arguments"]); argsMap != nil {
					if am := strings.TrimSpace(strAny(argsMap["message-id"], argsMap["messageId"])); am != "" {
						ownerMID = am
					}
					if ar := strings.TrimSpace(strAny(argsMap["resource-id"], argsMap["resourceId"])); ar != "" {
						rid = ar
					}
					if at := strings.TrimSpace(strAny(argsMap["type"])); at != "" {
						rType = at
					}
				}
			}
			if rType != "fileId" && rType != "mediaId" {
				rType = "mediaId"
			}
			put(rid, ownerMID, outerMID, rType)
		}
	}
	for _, m := range objs {
		msgID := strings.TrimSpace(strAny(m["messageId"], m["openMessageId"], m["msgId"]))
		if arr, ok := m["resourceRefs"].([]any); ok {
			indexRefs(arr, msgID, msgID)
		}
		if fwd, ok := m["forwarded"].([]any); ok {
			for _, fItem := range fwd {
				fm := asMap(fItem)
				if fm == nil {
					continue
				}
				fMsgID := strings.TrimSpace(strAny(fm["messageId"], fm["openMessageId"], fm["msgId"]))
				if fRefs, ok := fm["resourceRefs"].([]any); ok {
					indexRefs(fRefs, msgID, fMsgID)
				}
				fTxt := strAny(fm["text"], fm["content"])
				for _, ref := range ExtractDingTalkMediaRefs(fTxt) {
					put(ref.ResourceID, fMsgID, msgID, ref.IDType)
				}
			}
		}
		if msgID != "" {
			txt := strAny(m["text"], m["content"])
			for _, ref := range ExtractDingTalkMediaRefs(txt) {
				put(ref.ResourceID, msgID, msgID, ref.IDType)
			}
		}
	}
}

func resolveDingTalkResourceOwnerFromHistory(ctx context.Context, dwsBin, cid, resourceID string, task domain.Task) dtResourceOwnerHit {
	cid = strings.TrimSpace(cid)
	resourceID = strings.TrimSpace(resourceID)
	if dwsBin == "" || cid == "" || resourceID == "" {
		return dtResourceOwnerHit{}
	}
	cleanKey := strings.TrimLeft(resourceID, "@$")
	canonKey := CanonicalDingTalkMediaKey(resourceID)
	lookup := func(ent dtConvOwnerCacheEntry) (dtResourceOwnerHit, bool) {
		if h, ok := ent.ByExact[resourceID]; ok && (h.MsgID != "" || h.OuterMsgID != "") {
			return h, true
		}
		if cleanKey != "" {
			if h, ok := ent.ByClean[cleanKey]; ok && (h.MsgID != "" || h.OuterMsgID != "") {
				return h, true
			}
		}
		if canonKey != "" {
			if h, ok := ent.ByClean[canonKey]; ok && (h.MsgID != "" || h.OuterMsgID != "") {
				return h, true
			}
		}
		return dtResourceOwnerHit{}, false
	}

	dtMediaOwnerCacheMu.Lock()
	cached, hasCache := dtMediaOwnerCache[cid]
	dtMediaOwnerCacheMu.Unlock()
	if hasCache && time.Since(cached.FetchedAt) < 3*time.Minute {
		if h, ok := lookup(cached); ok {
			return h
		}
	}

	fetchBatch := func(extraArgs ...string) []map[string]any {
		args := []string{"chat", "+chat-messages", "--open-conversation-id", cid, "--limit", "80", "-f", "json"}
		args = append(args, extraArgs...)
		qCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		out, err := sysutil.RunHiddenCombinedOutput(qCtx, dwsBin, args, "", nil)
		if err != nil && len(out) == 0 {
			return nil
		}
		return decodeJSONObjects(string(extractJSONBlob(out)), "messages", "items", "list", "result", "data")
	}

	exact := map[string]dtResourceOwnerHit{}
	clean := map[string]dtResourceOwnerHit{}
	if hasCache && time.Since(cached.FetchedAt) < 10*time.Minute {
		for k, v := range cached.ByExact {
			exact[k] = v
		}
		for k, v := range cached.ByClean {
			clean[k] = v
		}
	}
	if !hasCache || time.Since(cached.FetchedAt) >= 3*time.Minute {
		indexDingTalkOwnerMessages(fetchBatch(), exact, clean)
	}
	ent := dtConvOwnerCacheEntry{FetchedAt: time.Now(), ByExact: exact, ByClean: clean}
	if h, ok := lookup(ent); ok {
		putDTMediaOwnerCache(cid, ent)
		return h
	}

	// Second pass: if the resource is older than the latest 80 messages, query around the task's creation/update window.
	if startStr, endStr, ok := dingTalkTimeWindow(task.SourceCreatedAt); ok {
		indexDingTalkOwnerMessages(fetchBatch("--start", startStr, "--end", endStr), exact, clean)
		ent.FetchedAt = time.Now()
		putDTMediaOwnerCache(cid, ent)
		if h, hit := lookup(ent); hit {
			return h
		}
	}
	putDTMediaOwnerCache(cid, ent)
	return dtResourceOwnerHit{}
}

// FetchDingTalkTaskMedia returns cached DingTalk media from disk immediately when available, or uses `dws`
// (`+messages-resource-download` for explicit mediaIds/fileIds, falling back to `--download-resources`) when needed.
func FetchDingTalkTaskMedia(ctx context.Context, cfg domain.AppSettings, task domain.Task, mediaDir string, force bool) ([]domain.SourceMedia, error) {
	if task.Source != domain.SourceDingTalkDida {
		return nil, nil
	}
	var textBuf strings.Builder
	textBuf.WriteString(task.Description)
	if task.LatestProgress != "" {
		textBuf.WriteString("\n")
		textBuf.WriteString(task.LatestProgress)
	}
	for _, c := range task.Comments {
		if c.Content != "" {
			textBuf.WriteString("\n")
			textBuf.WriteString(c.Content)
		}
	}
	refs := ExtractDingTalkMediaRefs(textBuf.String())

	// Index existing task.SourceMedia by CanonicalDingTalkMediaKey so dual $iw/@lQ encodings preserve RemoteCID/RemoteMsgID/LocalPath
	existingByCanon := map[string]domain.SourceMedia{}
	for _, sm := range task.SourceMedia {
		if sm.RemoteID == "" {
			continue
		}
		ck := CanonicalDingTalkMediaKey(sm.RemoteID)
		if prev, ok := existingByCanon[ck]; !ok || (prev.LocalPath == "" && sm.LocalPath != "") || (prev.RemoteMsgID == "" && sm.RemoteMsgID != "") {
			existingByCanon[ck] = sm
		}
	}

	// Fast path: scan already-downloaded files on disk (<2ms) and enrich them with matching ref metadata so MergeSourceMedia never duplicates!
	cached := scanLocalMediaDir(mediaDir, "dingtalk")
	enrichCached := func(list []domain.SourceMedia) []domain.SourceMedia {
		for i := range list {
			for _, ref := range refs {
				cleanKey := strings.TrimLeft(ref.ResourceID, "@$")
				if len(cleanKey) >= 10 && strings.Contains(list[i].Name, cleanKey) {
					list[i].RemoteID = ref.ResourceID
					isImg := list[i].Kind == "image" || ref.Kind == "image"
					if isImg {
						list[i].Kind = "image"
						list[i].Inline = true
						if ref.IDType == "fileId" {
							list[i].RemoteURL = "dingtalk-media://fileId:" + ref.ResourceID
						} else {
							list[i].RemoteURL = "dingtalk-media://" + ref.ResourceID
						}
					} else {
						list[i].RemoteURL = "dingtalk-file://" + ref.IDType + ":" + ref.ResourceID
					}
					if prev, ok := existingByCanon[CanonicalDingTalkMediaKey(ref.ResourceID)]; ok {
						if prev.RemoteCID != "" {
							list[i].RemoteCID = prev.RemoteCID
						}
						if prev.RemoteMsgID != "" {
							list[i].RemoteMsgID = prev.RemoteMsgID
						}
					}
					break
				}
			}
		}
		return list
	}
	cached = enrichCached(cached)

	if len(cached) > 0 && !force {
		allPresent := true
		for _, ref := range refs {
			refCanon := CanonicalDingTalkMediaKey(ref.ResourceID)
			if prev, ok := existingByCanon[refCanon]; ok && prev.LocalPath != "" {
				if st, sErr := os.Stat(prev.LocalPath); sErr == nil && st.Size() > 0 {
					continue
				}
			}
			cleanKey := strings.TrimLeft(ref.ResourceID, "@$")
			found := false
			for _, cm := range cached {
				if (len(cleanKey) >= 10 && strings.Contains(cm.Name, cleanKey)) || (cm.RemoteID != "" && CanonicalDingTalkMediaKey(cm.RemoteID) == refCanon) {
					found = true
					break
				}
			}
			if !found {
				allPresent = false
				break
			}
		}
		if allPresent {
			return cached, nil
		}
	}

	// Direct resource download for explicit `[图片消息](mediaId=@...)`, `[视频消息](mediaId=@...)`, `[文件消息](fileId=...)`, `[文件] ... fileId: ...` tokens!
	if len(refs) > 0 {
		var downloaded []domain.SourceMedia
		for _, ref := range refs {
			refCanon := CanonicalDingTalkMediaKey(ref.ResourceID)
			prev := existingByCanon[refCanon]
			lp, fn, sz, mt, dErr := DownloadDingTalkMediaResourceWithMsg(ctx, cfg, task, ref.ResourceID, ref.IDType, prev.RemoteCID, prev.RemoteMsgID, mediaDir)
			if dErr != nil || lp == "" {
				continue
			}
			isImg := IsImageMedia(fn, mt) || ref.Kind == "image"
			kind := "file"
			remoteURL := "dingtalk-file://" + ref.IDType + ":" + ref.ResourceID
			if isImg {
				kind = "image"
				if ref.IDType == "fileId" {
					remoteURL = "dingtalk-media://fileId:" + ref.ResourceID
				} else {
					remoteURL = "dingtalk-media://" + ref.ResourceID
				}
			}
			downloaded = append(downloaded, domain.SourceMedia{
				ID:          stableMediaID("dt_m", refCanon),
				Name:        fn,
				Kind:        kind,
				MimeType:    mt,
				SizeBytes:   sz,
				Source:      "dingtalk",
				RemoteID:    ref.ResourceID,
				RemoteURL:   remoteURL,
				RemoteCID:   prev.RemoteCID,
				RemoteMsgID: prev.RemoteMsgID,
				LocalPath:   lp,
				Inline:      isImg,
			})
		}
		if len(downloaded) > 0 {
			return MergeSourceMedia(downloaded, cached), nil
		}
	}

	desc := task.Description + " " + task.Title
	hasMediaHint := strings.Contains(desc, "[图片") || strings.Contains(desc, "截图") ||
		strings.Contains(desc, "[文件") || strings.Contains(desc, "[视频") || strings.Contains(desc, "[语音") ||
		strings.Contains(desc, "附件") || strings.Contains(desc, "媒体")
	cid, _ := ExtractDingTalkAnchor(task)
	group := strings.TrimSpace(task.SourceChannel)
	group = strings.TrimSpace(strings.TrimPrefix(group, "钉钉 · "))
	if group == "单聊" || group == "群聊" || group == "钉钉" {
		group = ""
	}
	if !hasMediaHint || (cid == "" && group == "") {
		return cached, nil
	}

	st := ProbeDWSCached(ctx, cfg)
	if !st.Ready {
		return cached, nil
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		return cached, err
	}

	args := []string{"chat", "+chat-messages", "--limit", "25", "--download-resources", "--output-dir", ".", "-f", "json"}
	if cid != "" {
		args = append(args, "--open-conversation-id", cid)
	} else {
		args = append(args, "--group", group)
	}
	if startStr, endStr, ok := dingTalkTimeWindow(task.SourceCreatedAt); ok {
		args = append(args, "--start", startStr, "--end", endStr)
	}

	dCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	_, _ = sysutil.RunHiddenCombinedOutput(dCtx, st.Path, args, mediaDir, nil)
	pruneMediaDirLazy(mediaDir)

	return enrichCached(scanLocalMediaDir(mediaDir, "dingtalk")), nil
}

func scanLocalMediaDir(mediaDir, source string) []domain.SourceMedia {
	var out []domain.SourceMedia
	_ = filepath.WalkDir(mediaDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		lowName := strings.ToLower(name)
		if strings.HasPrefix(name, ".") || strings.HasSuffix(lowName, ".tmp") || strings.HasSuffix(lowName, ".part") {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext == ".json" && strings.HasPrefix(lowName, "messages") {
			return nil
		}
		info, iErr := d.Info()
		var sz int64
		if iErr == nil {
			sz = info.Size()
		}
		if sz == 0 {
			return nil
		}
		mt := detectFileMime(p)
		kind := "file"
		if imgExtSet[ext] || strings.HasPrefix(strings.ToLower(mt), "image/") {
			kind = "image"
		}
		out = append(out, domain.SourceMedia{
			ID:        stableMediaID("dt_f", p),
			Name:      name,
			Kind:      kind,
			MimeType:  mt,
			SizeBytes: sz,
			Source:    source,
			LocalPath: p,
		})
		return nil
	})
	return out
}

// isBlockedMediaIP reports whether addr is a non-public destination blocked for SSRF protection.
// Note: 198.18.0.0/15 (fake-IP TUN proxy range used by Clash/Mihomo/FlClash) is intentionally NOT blocked.
func isBlockedMediaIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() ||
		addr.IsInterfaceLocalMulticast() {
		return true
	}
	if addr.Is4() {
		for _, pfx := range mediaBlockedV4Prefixes {
			if pfx.Contains(addr) {
				return true
			}
		}
		return false
	}
	for _, pfx := range mediaBlockedV6Prefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

func isBlockedMediaHostName(host string) bool {
	lowHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return lowHost == "localhost" ||
		strings.HasSuffix(lowHost, ".localhost") ||
		strings.HasSuffix(lowHost, ".local") ||
		strings.HasSuffix(lowHost, ".internal")
}

func validateMediaDownloadURL(u *url.URL) error {
	if u == nil {
		return errors.New("仅支持下载 http/https 来源附件")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return errors.New("仅支持下载 http/https 来源附件")
	}
	host := strings.TrimSpace(u.Hostname())
	if strings.TrimSpace(u.Host) == "" || host == "" {
		return errors.New("附件地址缺少主机名")
	}
	if allowPrivateMediaDownloadsForTest.Load() {
		return nil
	}
	if isBlockedMediaHostName(host) {
		return errBlockedMediaTarget
	}
	if addr, err := netip.ParseAddr(host); err == nil && isBlockedMediaIP(addr) {
		return errBlockedMediaTarget
	}
	return nil
}

func mediaSafeDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if allowPrivateMediaDownloadsForTest.Load() {
		dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		return dialer.DialContext(ctx, network, address)
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, addr string, _ syscall.RawConn) error {
			h, _, sErr := net.SplitHostPort(addr)
			if sErr != nil {
				return sErr
			}
			parsed, pErr := netip.ParseAddr(h)
			if pErr != nil || isBlockedMediaIP(parsed) {
				return errBlockedMediaTarget
			}
			return nil
		},
	}
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if isBlockedMediaIP(ip) {
			return nil, errBlockedMediaTarget
		}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
	}
	if isBlockedMediaHostName(host) {
		return nil, errBlockedMediaTarget
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("无法解析附件主机地址：%s", host)
	}
	for _, ipAddr := range ips {
		addr, ok := netip.AddrFromSlice(ipAddr.IP)
		if !ok || isBlockedMediaIP(addr) {
			return nil, errBlockedMediaTarget
		}
	}
	var lastErr error
	for _, ipAddr := range ips {
		targetHost := ipAddr.IP.String()
		if ipAddr.Zone != "" {
			targetHost += "%" + ipAddr.Zone
		}
		conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(targetHost, port))
		if dErr == nil {
			return conn, nil
		}
		lastErr = dErr
	}
	return nil, lastErr
}

func sameMediaRedirectOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func mediaCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 5 {
		return errors.New("远端附件重定向次数过多")
	}
	if err := validateMediaDownloadURL(req.URL); err != nil {
		return err
	}
	if len(via) > 0 {
		prev := via[len(via)-1].URL
		orig := via[0].URL
		if !sameMediaRedirectOrigin(req.URL, prev) || !sameMediaRedirectOrigin(req.URL, orig) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
		}
	}
	return nil
}

// DownloadMediaFile downloads a remote HTTP/HTTPS attachment into targetDir atomically (50MB max) using keep-alive pooling.
func DownloadMediaFile(ctx context.Context, rawURL, fileName, bearerToken, targetDir string) (localPath string, sizeBytes int64, mimeType string, err error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", 0, "", errors.New("仅支持下载 http/https 来源附件")
	}
	if err := validateMediaDownloadURL(u); err != nil {
		return "", 0, "", err
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return "", 0, "", err
	}
	dCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(dCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", 0, "", err
	}
	host := strings.ToLower(u.Hostname())
	if bearerToken != "" && u.Scheme == "https" &&
		(host == "dida365.com" || strings.HasSuffix(host, ".dida365.com") ||
			host == "ticktick.com" || strings.HasSuffix(host, ".ticktick.com")) {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(bearerToken))
	}
	resp, err := mediaHTTPClient.Do(req)
	if err != nil {
		return "", 0, "", fmt.Errorf("下载附件失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", 0, "", fmt.Errorf("下载附件返回 HTTP %d", resp.StatusCode)
	}

	ct := strings.Split(resp.Header.Get("Content-Type"), ";")[0]
	ct = strings.TrimSpace(ct)
	// Reject HTML login redirect pages masquerading as an image download!
	if IsImageMedia(fileName, "") && strings.Contains(strings.ToLower(ct), "text/html") {
		return "", 0, "", errors.New("下载链接需要登录鉴权（返回了 HTML 登录页），需通过平台接口刷新签名地址")
	}
	cleanName := sanitizeMediaFilename(fileName)
	if filepath.Ext(cleanName) == "" && ct != "" {
		if exts, _ := mime.ExtensionsByType(ct); len(exts) > 0 {
			cleanName += exts[0]
		}
	}
	dst := filepath.Join(targetDir, cleanName)
	f, err := os.CreateTemp(targetDir, ".dl-*.part")
	if err != nil {
		return "", 0, "", err
	}
	tmp := f.Name()
	_ = f.Chmod(0o644)
	const maxBytes = 50 * 1024 * 1024
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n > maxBytes {
		_ = os.Remove(tmp)
		if n > maxBytes {
			return "", 0, "", errors.New("远端附件超过 50MB 上限")
		}
		if copyErr != nil {
			return "", 0, "", copyErr
		}
		return "", 0, "", closeErr
	}
	var renameErr error
	for attempt := 0; attempt < 5; attempt++ {
		if renameErr = os.Rename(tmp, dst); renameErr == nil {
			break
		}
		time.Sleep(time.Duration(attempt+1) * 15 * time.Millisecond)
	}
	if renameErr != nil {
		// On Windows, concurrent downloads of the identical target filename can transiently collide in MoveFileExW;
		// if a peer download already committed the exact file size, treat as success cleanly.
		if info, statErr := os.Stat(dst); statErr == nil && info.Size() == n {
			_ = os.Remove(tmp)
		} else {
			_ = os.Remove(tmp)
			return "", 0, "", renameErr
		}
	}
	if ct == "" {
		ct = mime.TypeByExtension(strings.ToLower(filepath.Ext(dst)))
	}
	pruneMediaDirLazy(targetDir)
	return dst, n, ct, nil
}

func dingTalkTimeWindow(createdAt string) (startStr, endStr string, ok bool) {
	s := strings.TrimSpace(createdAt)
	if s == "" {
		return "", "", false
	}
	now := time.Now()
	if strings.HasPrefix(s, "今日 ") || strings.HasPrefix(s, "今天 ") {
		s = now.Format("2006-01-02") + " " + strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "今日 "), "今天 "))
	} else if strings.HasPrefix(s, "昨日 ") || strings.HasPrefix(s, "昨天 ") {
		s = now.AddDate(0, 0, -1).Format("2006-01-02") + " " + strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "昨日 "), "昨天 "))
	}
	var t time.Time
	var err error
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "01-02 15:04", "2006/01/02 15:04"} {
		t, err = time.ParseInLocation(layout, s, time.Local)
		if err == nil {
			if t.Year() == 0 {
				t = time.Date(now.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, time.Local)
				if t.After(now.Add(48 * time.Hour)) {
					t = t.AddDate(-1, 0, 0)
				}
			}
			return t.Add(-12 * time.Minute).Format("2006-01-02 15:04:05"), t.Add(12 * time.Minute).Format("2006-01-02 15:04:05"), true
		}
	}
	return "", "", false
}

func guessMediaName(rawURL, kind string, idx int) string {
	base := filepath.Base(stripQuery(rawURL))
	if base != "" && base != "." && base != "/" && len(base) <= 80 && strings.Contains(base, ".") {
		return sanitizeMediaFilename(base)
	}
	if kind == "image" {
		return fmt.Sprintf("image-%d.png", idx)
	}
	return fmt.Sprintf("attachment-%d.bin", idx)
}

func stripQuery(u string) string {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		return u[:i]
	}
	return u
}

func sanitizeMediaFilename(s string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(s) {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			sb.WriteByte('_')
		default:
			if r >= 0x20 {
				sb.WriteRune(r)
			}
		}
	}
	out := strings.Trim(sb.String(), ". ")
	if out == "" {
		return "attachment.bin"
	}
	return out
}
