package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

var (
	htmlImgTagRe   = regexp.MustCompile(`(?is)<img\b[^>]*>`)
	htmlAttrSrcRe  = regexp.MustCompile(`(?is)\bsrc\s*=\s*["']([^"']+)["']`)
	htmlAttrAltRe  = regexp.MustCompile(`(?is)\balt\s*=\s*["']([^"']*)["']`)
	htmlAttrFileRe = regexp.MustCompile(`(?is)\bdata-(?:file-id|attachment-id|id)\s*=\s*["']([^"']+)["']`)
	mdImgRe        = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	mdLinkRe       = regexp.MustCompile(`(?:^|[^!])\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	dtMediaRefRe   = regexp.MustCompile(`\[([^\]]*)\]\(\s*(mediaId|fileId)\s*=\s*([^)\s]+)\s*\)`)
	yxFileIDInURL  = regexp.MustCompile(`(?i)(?:fileIdentifier=|fileId=|/files/|/attachments/)([a-f0-9]{16,64}|\d{5,16})`)
	imgExtSet      = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".bmp": true, ".svg": true}
	fileExtSet     = map[string]bool{
		".pdf": true, ".doc": true, ".docx": true, ".xls": true, ".xlsx": true, ".ppt": true, ".pptx": true,
		".csv": true, ".txt": true, ".md": true, ".log": true, ".json": true, ".xml": true, ".yaml": true, ".yml": true,
		".zip": true, ".rar": true, ".7z": true, ".tar": true, ".gz": true,
		".mp4": true, ".mov": true, ".mkv": true, ".avi": true, ".webm": true, ".m4v": true,
		".mp3": true, ".wav": true, ".m4a": true, ".amr": true, ".ogg": true, ".aac": true,
		".apk": true, ".ipa": true, ".dmg": true,
	}
	mediaHTTPClient = &http.Client{
		Timeout: 25 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        32,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     60 * time.Second,
		},
	}
)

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

// MergeSourceMedia merges newly discovered remote/local media into an existing list while preserving downloaded LocalPaths.
func MergeSourceMedia(existing, incoming []domain.SourceMedia) []domain.SourceMedia {
	if len(incoming) == 0 {
		return existing
	}
	byKey := map[string]domain.SourceMedia{}
	order := []string{}
	mediaKey := func(m domain.SourceMedia) string {
		if m.RemoteID != "" {
			return "rid:" + m.RemoteID
		}
		if m.LocalPath != "" {
			return "loc:" + strings.ToLower(filepath.Clean(m.LocalPath))
		}
		if m.RemoteURL != "" {
			return "url:" + stripQuery(m.RemoteURL)
		}
		return "name:" + m.Name
	}
	for _, m := range existing {
		k := mediaKey(m)
		if _, ok := byKey[k]; !ok {
			order = append(order, k)
		}
		byKey[k] = m
	}
	for _, m := range incoming {
		k := mediaKey(m)
		if prev, ok := byKey[k]; ok {
			if m.LocalPath == "" && prev.LocalPath != "" {
				m.LocalPath = prev.LocalPath
			}
			if m.ID == "" && prev.ID != "" {
				m.ID = prev.ID
			}
			if m.RemoteURL == "" && prev.RemoteURL != "" {
				m.RemoteURL = prev.RemoteURL
			}
			if m.SizeBytes == 0 && prev.SizeBytes > 0 {
				m.SizeBytes = prev.SizeBytes
			}
			if prev.Inline || m.Inline {
				m.Inline = true
			}
			byKey[k] = m
		} else {
			order = append(order, k)
			byKey[k] = m
		}
	}
	out := make([]domain.SourceMedia, 0, len(order))
	for i, k := range order {
		m := byKey[k]
		if m.ID == "" {
			m.ID = fmt.Sprintf("sm_%d", i+1)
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
	client := NewMCPClient(ep, cfg.YunxiaoToken, 15*time.Second)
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
	Kind       string // "image" | "video" | "file"
}

// ExtractDingTalkMediaRefs finds all `[label](mediaId=...)` and `[label](fileId=...)` tokens embedded in DingTalk text.
func ExtractDingTalkMediaRefs(text string) []DingTalkMediaRef {
	matches := dtMediaRefRe.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []DingTalkMediaRef
	for _, m := range matches {
		if len(m) < 4 {
			continue
		}
		lbl := strings.TrimSpace(m[1])
		idType := strings.TrimSpace(m[2])
		resID := strings.TrimSpace(m[3])
		if resID == "" || seen[resID] {
			continue
		}
		seen[resID] = true
		lowLbl := strings.ToLower(lbl)
		kind := "file"
		if idType == "mediaId" && (strings.Contains(lbl, "图片") || strings.Contains(lowLbl, "image") || strings.Contains(lowLbl, "img") || IsImageMedia(lbl, "")) {
			kind = "image"
		} else if strings.Contains(lbl, "视频") || strings.Contains(lowLbl, "video") || strings.HasSuffix(lowLbl, ".mp4") || strings.HasSuffix(lowLbl, ".mov") || strings.HasSuffix(lowLbl, ".mkv") || strings.HasSuffix(lowLbl, ".webm") {
			kind = "video"
		}
		out = append(out, DingTalkMediaRef{
			Label:      lbl,
			IDType:     idType,
			ResourceID: resID,
			Kind:       kind,
		})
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

// DownloadDingTalkMediaResource downloads a single DingTalk image/video/file resource by mediaId/fileId via
// `dws chat +messages-resource-download` into mediaDir (reusing already-downloaded disk cache in <1ms).
func DownloadDingTalkMediaResource(ctx context.Context, cfg domain.AppSettings, task domain.Task, resourceID, explicitType, mediaDir string) (localPath, fileName string, sizeBytes int64, mimeType string, err error) {
	resourceID = strings.TrimSpace(resourceID)
	if resourceID == "" {
		return "", "", 0, "", errors.New("缺少钉钉媒体资源 ID")
	}
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		return "", "", 0, "", err
	}
	cleanKey := strings.TrimPrefix(resourceID, "@")
	// Fast cache hit: check if mediaDir already contains a downloaded file matching this resourceId
	if entries, rErr := os.ReadDir(mediaDir); rErr == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if cleanKey != "" && strings.Contains(name, cleanKey) {
				full := filepath.Join(mediaDir, name)
				if info, sErr := os.Stat(full); sErr == nil && info.Size() > 0 {
					return full, name, info.Size(), mime.TypeByExtension(strings.ToLower(filepath.Ext(name))), nil
				}
			}
		}
	}

	st := ProbeDWSCached(ctx, cfg)
	if !st.Ready || st.Path == "" {
		return "", "", 0, "", errors.New("本机 dws CLI 未就绪，无法提取钉钉文件或图片")
	}
	cid, msgID := ExtractDingTalkAnchor(task)

	resType := strings.TrimSpace(explicitType)
	if resType == "" {
		resType = "mediaId"
		if !strings.HasPrefix(resourceID, "@") && strings.Contains(strings.ToLower(task.Description), "fileid="+strings.ToLower(resourceID)) {
			resType = "fileId"
		}
	}
	if resType == "mediaId" && msgID == "" {
		return "", "", 0, "", errors.New("缺少钉钉消息锚点（messageId），无法下载媒体文件")
	}

	args := []string{
		"chat", "+messages-resource-download",
		"--resource-id", resourceID,
		"--type", resType,
		"--output", ".",
		"--overwrite",
		"-f", "json",
	}
	if msgID != "" {
		args = append(args, "--message-id", msgID)
	}
	if cid != "" {
		args = append(args, "--open-conversation-id", cid)
	}

	dCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(dCtx, st.Path, args...)
	cmd.Dir = mediaDir
	sysutil.ConfigureCmdLifecycle(cmd)
	out, cmdErr := cmd.CombinedOutput()

	var relPath string
	if blob := extractJSONBlob(out); len(blob) > 0 {
		var obj map[string]any
		if json.Unmarshal(blob, &obj) == nil {
			relPath = strings.TrimSpace(strAny(obj["localPath"], obj["path"], obj["filePath"]))
			if relPath == "" {
				if dataObj := asMap(obj["data"]); dataObj != nil {
					relPath = strings.TrimSpace(strAny(dataObj["localPath"], dataObj["path"], dataObj["filePath"]))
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
			return full, name, info.Size(), mime.TypeByExtension(strings.ToLower(filepath.Ext(name))), nil
		}
	}
	// Fallback scan in mediaDir for freshly downloaded file matching cleanKey
	if entries, rErr := os.ReadDir(mediaDir); rErr == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if cleanKey != "" && strings.Contains(name, cleanKey) {
				full := filepath.Join(mediaDir, name)
				if info, sErr := os.Stat(full); sErr == nil && info.Size() > 0 {
					return full, name, info.Size(), mime.TypeByExtension(strings.ToLower(filepath.Ext(name))), nil
				}
			}
		}
	}
	if cmdErr != nil {
		return "", "", 0, "", fmt.Errorf("提取钉钉资源失败: %w", cmdErr)
	}
	return "", "", 0, "", errors.New("未找到下载后的钉钉文件")
}

// FetchDingTalkTaskMedia returns cached DingTalk media from disk immediately when available, or uses `dws`
// (`+messages-resource-download` for explicit mediaIds/fileIds, falling back to `--download-resources`) when needed.
func FetchDingTalkTaskMedia(ctx context.Context, cfg domain.AppSettings, task domain.Task, mediaDir string, force bool) ([]domain.SourceMedia, error) {
	if task.Source != domain.SourceDingTalkDida {
		return nil, nil
	}
	// Fast path: scan already-downloaded files on disk (<2ms) without spawning dws.exe!
	cached := scanLocalMediaDir(mediaDir, "dingtalk")
	if len(cached) > 0 && !force {
		return cached, nil
	}

	// Direct resource download for explicit `[图片消息](mediaId=@...)`, `[视频消息](mediaId=@...)`, `[文件消息](fileId=...)` tokens!
	if refs := ExtractDingTalkMediaRefs(task.Description); len(refs) > 0 {
		var downloaded []domain.SourceMedia
		for idx, ref := range refs {
			lp, fn, sz, mt, dErr := DownloadDingTalkMediaResource(ctx, cfg, task, ref.ResourceID, ref.IDType, mediaDir)
			if dErr != nil || lp == "" {
				continue
			}
			isImg := IsImageMedia(fn, mt) || ref.Kind == "image"
			kind := "file"
			remoteURL := "dingtalk-file://" + ref.IDType + ":" + ref.ResourceID
			if isImg {
				kind = "image"
				remoteURL = "dingtalk-media://" + ref.ResourceID
			}
			downloaded = append(downloaded, domain.SourceMedia{
				ID:        fmt.Sprintf("dt_m_%d", idx+1),
				Name:      fn,
				Kind:      kind,
				MimeType:  mt,
				SizeBytes: sz,
				Source:    "dingtalk",
				RemoteID:  ref.ResourceID,
				RemoteURL: remoteURL,
				LocalPath: lp,
				Inline:    isImg, // Images render directly inline in description; files/videos also appear in standalone attachments
			})
		}
		if len(downloaded) > 0 {
			return downloaded, nil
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

	args := []string{"chat", "+chat-messages", "--limit", "25", "--download-resources", "-f", "json"}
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
	cmd := exec.CommandContext(dCtx, st.Path, args...)
	cmd.Dir = mediaDir
	sysutil.ConfigureCmdLifecycle(cmd)
	_, _ = cmd.CombinedOutput()

	return scanLocalMediaDir(mediaDir, "dingtalk"), nil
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
		ext := strings.ToLower(filepath.Ext(name))
		if ext == ".json" && strings.HasPrefix(strings.ToLower(name), "messages") {
			return nil
		}
		if !imgExtSet[ext] && !fileExtSet[ext] {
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
		kind := "file"
		if imgExtSet[ext] {
			kind = "image"
		}
		out = append(out, domain.SourceMedia{
			ID:        fmt.Sprintf("dt_m_%d", len(out)+1),
			Name:      name,
			Kind:      kind,
			MimeType:  mime.TypeByExtension(ext),
			SizeBytes: sz,
			Source:    source,
			LocalPath: p,
		})
		return nil
	})
	return out
}

// DownloadMediaFile downloads a remote HTTP/HTTPS attachment into targetDir atomically (50MB max) using keep-alive pooling.
func DownloadMediaFile(ctx context.Context, rawURL, fileName, bearerToken, targetDir string) (localPath string, sizeBytes int64, mimeType string, err error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", 0, "", errors.New("仅支持下载 http/https 来源附件")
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
	return dst, n, ct, nil
}

func dingTalkTimeWindow(createdAt string) (startStr, endStr string, ok bool) {
	s := strings.TrimSpace(createdAt)
	if s == "" {
		return "", "", false
	}
	now := time.Now()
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
