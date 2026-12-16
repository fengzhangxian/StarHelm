package sources

import (
	"encoding/json"
	"fmt"
	stdhtml "html"
	"regexp"
	"strconv"
	"strings"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var (
	reRichHTMLTag     = regexp.MustCompile(`(?i)</?(?:p|div|br|hr|article|section|h[1-6]|ul|ol|li|strong|b|em|i|del|s|strike|code|pre|blockquote|a|img|table|thead|tbody|tr|th|td|span|font)\b[^>]*>`)
	reInlineSpace     = regexp.MustCompile(`[ \t\r\n]+`)
	reQuillIndent     = regexp.MustCompile(`(?:^|\s)ql-indent-(\d+)(?:\s|$)`)
	reCodeLangClass   = regexp.MustCompile(`(?:^|\s)(?:language|lang)-([a-zA-Z0-9_+#.-]+)`)
	reFmtDiffStripMD  = regexp.MustCompile(`(?m)^(?:\s{0,6}#{1,6}\s+|\s*[-*+•]\s+|\s*\d+\.\s+|\s*>\s?)`)
	reFmtDiffInlineMD = regexp.MustCompile("(?s)```[a-zA-Z0-9_+#.-]*\\s*|```|\\*\\*|__|~~|`")
)

// cleanRichDescription unwraps Yunxiao {"htmlValue":"..."} / {"markdown":"..."} JSON payloads
// and preserves Markdown structure (converting HTML rich-text into faithful Markdown with headings,
// nested lists, bold/italic/strike, inline code, fenced code blocks, quotes, links, images, and tables).
func cleanRichDescription(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	fromMarkdownKey := false
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		var obj map[string]any
		if json.Unmarshal([]byte(s), &obj) == nil {
			// Prefer explicit markdown first, then rich htmlValue (preserving headings/lists/code) over stripped plainText.
			for _, k := range []string{"markdown", "htmlValue", "value", "content", "text", "plainText"} {
				if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
					s = v
					fromMarkdownKey = (k == "markdown")
					break
				}
			}
		}
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if !fromMarkdownKey && strings.Contains(s, "<") && strings.Contains(s, ">") && reRichHTMLTag.MatchString(s) {
		if md := htmlToMarkdown(s); md != "" {
			return md
		}
	}
	return normalizePreservedMarkdown(s)
}

// normalizePreservedMarkdown cleans line endings and excess blank lines while preserving
// Markdown indentation (nested lists, code blocks) and paragraph breaks.
func normalizePreservedMarkdown(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	inFence := false
	out := make([]string, 0, len(lines))
	blankRun := 0
	for _, ln := range lines {
		tr := strings.TrimSpace(ln)
		if strings.HasPrefix(tr, "```") {
			inFence = !inFence
			blankRun = 0
			out = append(out, strings.TrimRight(ln, " \t"))
			continue
		}
		if inFence {
			out = append(out, strings.TrimRight(ln, "\r"))
			continue
		}
		if tr == "" {
			blankRun++
			if len(out) > 0 && blankRun == 1 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, strings.TrimRight(ln, " \t"))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// isPureFormattingChange reports whether two descriptions have identical visible text once
// Markdown formatting markers and blank-line spacing are ignored (so upgrading legacy plain-text
// Yunxiao descriptions to rich Markdown does not fire false "远端描述已修改" alerts).
func isPureFormattingChange(oldDesc, newDesc string) bool {
	if strings.TrimSpace(oldDesc) == "" || strings.TrimSpace(newDesc) == "" {
		return false
	}
	return canonicalPlainForDiff(oldDesc) == canonicalPlainForDiff(newDesc)
}

func canonicalPlainForDiff(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = reFmtDiffStripMD.ReplaceAllString(s, "")
	s = reFmtDiffInlineMD.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case ' ', '\t', '\n', '\r', '\u00a0', '\u3000':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

type htmlMDState struct {
	inPre     bool
	inCode    bool
	inStrong  bool
	inEm      bool
	inDel     bool
	inTable   bool
	listDepth int
}

func htmlToMarkdown(raw string) string {
	bodyCtx := &xhtml.Node{
		Type:     xhtml.ElementNode,
		DataAtom: atom.Body,
		Data:     "body",
	}
	nodes, err := xhtml.ParseFragment(strings.NewReader(raw), bodyCtx)
	if err != nil || len(nodes) == 0 {
		return fallbackStripHTMLToText(raw)
	}
	var buf strings.Builder
	renderHTMLNodes(&buf, nodes, htmlMDState{})
	return normalizePreservedMarkdown(buf.String())
}

func fallbackStripHTMLToText(s string) string {
	s = htmlImgTagRe.ReplaceAllStringFunc(s, func(tag string) string {
		srcM := htmlAttrSrcRe.FindStringSubmatch(tag)
		if len(srcM) < 2 || strings.TrimSpace(srcM[1]) == "" {
			return ""
		}
		srcURL := strings.TrimSpace(srcM[1])
		alt := "图片"
		if altM := htmlAttrAltRe.FindStringSubmatch(tag); len(altM) > 1 && strings.TrimSpace(altM[1]) != "" {
			alt = strings.TrimSpace(altM[1])
		}
		return "\n![" + alt + "](" + srcURL + ")\n"
	})
	s = htmlBlockBreakRe.ReplaceAllString(s, "\n")
	s = htmlTagRe.ReplaceAllString(s, "")
	s = stdhtml.UnescapeString(s)
	return normalizePreservedMarkdown(s)
}

func htmlAttr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return strings.TrimSpace(a.Val)
		}
	}
	return ""
}

func ensureBlankLine(b *strings.Builder) {
	s := b.String()
	if s == "" {
		return
	}
	if strings.HasSuffix(s, "\n\n") {
		return
	}
	if strings.HasSuffix(s, "\n") {
		b.WriteByte('\n')
		return
	}
	b.WriteString("\n\n")
}

func ensureSingleNewline(b *strings.Builder) {
	s := b.String()
	if s == "" || strings.HasSuffix(s, "\n") {
		return
	}
	b.WriteByte('\n')
}

func renderHTMLNodes(b *strings.Builder, nodes []*xhtml.Node, st htmlMDState) {
	for _, n := range nodes {
		renderHTMLNode(b, n, st)
	}
}

func renderHTMLChildren(b *strings.Builder, parent *xhtml.Node, st htmlMDState) {
	for c := parent.FirstChild; c != nil; c = c.NextSibling {
		renderHTMLNode(b, c, st)
	}
}

func wrapInlineStyle(inner, marker string) string {
	if strings.TrimSpace(inner) == "" {
		return inner
	}
	leadLen := len(inner) - len(strings.TrimLeft(inner, " \t"))
	trailLen := len(inner) - len(strings.TrimRight(inner, " \t"))
	lead := inner[:leadLen]
	trail := ""
	coreEnd := len(inner) - trailLen
	if trailLen > 0 && coreEnd >= leadLen {
		trail = inner[coreEnd:]
	} else {
		coreEnd = len(inner)
	}
	core := inner[leadLen:coreEnd]
	if core == "" {
		return inner
	}
	return lead + marker + core + marker + trail
}

func formatInlineCode(raw string) string {
	txt := strings.ReplaceAll(raw, "\u00a0", " ")
	txt = strings.TrimSpace(txt)
	if txt == "" {
		return ""
	}
	if strings.Contains(txt, "`") {
		return "`` " + txt + " ``"
	}
	return "`" + txt + "`"
}

func renderHTMLNode(b *strings.Builder, n *xhtml.Node, st htmlMDState) {
	if n == nil {
		return
	}
	switch n.Type {
	case xhtml.TextNode:
		if st.inPre || st.inCode {
			b.WriteString(n.Data)
			return
		}
		txt := strings.ReplaceAll(n.Data, "\u00a0", " ")
		txt = reInlineSpace.ReplaceAllString(txt, " ")
		if txt == " " {
			cur := b.String()
			if cur == "" || strings.HasSuffix(cur, "\n") || strings.HasSuffix(cur, " ") {
				return
			}
		}
		b.WriteString(txt)
		return
	case xhtml.ElementNode:
		// handled below
	default:
		renderHTMLChildren(b, n, st)
		return
	}

	tag := strings.ToLower(n.Data)
	switch tag {
	case "script", "style", "noscript", "template":
		return

	case "h1", "h2", "h3", "h4", "h5", "h6":
		lvl := int(tag[1] - '0')
		var inner strings.Builder
		childSt := st
		childSt.inStrong = true // headings are already bold; avoid redundant ** inside ###
		renderHTMLChildren(&inner, n, childSt)
		txt := strings.TrimSpace(strings.ReplaceAll(inner.String(), "\n", " "))
		if txt == "" {
			return
		}
		ensureBlankLine(b)
		b.WriteString(strings.Repeat("#", lvl))
		b.WriteByte(' ')
		b.WriteString(txt)
		b.WriteString("\n\n")

	case "p":
		var inner strings.Builder
		renderHTMLChildren(&inner, n, st)
		txt := strings.TrimSpace(inner.String())
		if txt == "" {
			return
		}
		if st.inTable {
			if b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
				b.WriteString(" ")
			}
			b.WriteString(txt)
			return
		}
		ensureBlankLine(b)
		b.WriteString(txt)
		b.WriteString("\n\n")

	case "br":
		if st.inTable {
			b.WriteString(" ")
		} else {
			b.WriteByte('\n')
		}

	case "hr":
		ensureBlankLine(b)
		b.WriteString("---\n\n")

	case "strong", "b":
		if st.inPre || st.inCode || st.inStrong {
			renderHTMLChildren(b, n, st)
			return
		}
		var inner strings.Builder
		childSt := st
		childSt.inStrong = true
		renderHTMLChildren(&inner, n, childSt)
		b.WriteString(wrapInlineStyle(inner.String(), "**"))

	case "em", "i":
		if st.inPre || st.inCode || st.inEm {
			renderHTMLChildren(b, n, st)
			return
		}
		var inner strings.Builder
		childSt := st
		childSt.inEm = true
		renderHTMLChildren(&inner, n, childSt)
		b.WriteString(wrapInlineStyle(inner.String(), "*"))

	case "del", "s", "strike":
		if st.inPre || st.inCode || st.inDel {
			renderHTMLChildren(b, n, st)
			return
		}
		var inner strings.Builder
		childSt := st
		childSt.inDel = true
		renderHTMLChildren(&inner, n, childSt)
		b.WriteString(wrapInlineStyle(inner.String(), "~~"))

	case "code":
		if st.inPre {
			renderHTMLChildren(b, n, st)
			return
		}
		var inner strings.Builder
		childSt := st
		childSt.inCode = true
		renderHTMLChildren(&inner, n, childSt)
		b.WriteString(formatInlineCode(inner.String()))

	case "pre":
		lang := detectPreLang(n)
		var raw strings.Builder
		childSt := st
		childSt.inPre = true
		childSt.inCode = true
		renderHTMLChildren(&raw, n, childSt)
		code := strings.Trim(strings.ReplaceAll(raw.String(), "\r\n", "\n"), "\n")
		if code == "" {
			return
		}
		fence := "```"
		if strings.Contains(code, "```") {
			fence = "````"
		}
		ensureBlankLine(b)
		b.WriteString(fence)
		b.WriteString(lang)
		b.WriteByte('\n')
		b.WriteString(code)
		b.WriteByte('\n')
		b.WriteString(fence)
		b.WriteString("\n\n")

	case "blockquote":
		var inner strings.Builder
		renderHTMLChildren(&inner, n, st)
		txt := normalizePreservedMarkdown(inner.String())
		if txt == "" {
			return
		}
		ensureBlankLine(b)
		for idx, ln := range strings.Split(txt, "\n") {
			if idx > 0 {
				b.WriteByte('\n')
			}
			if strings.TrimSpace(ln) == "" {
				b.WriteByte('>')
			} else {
				b.WriteString("> ")
				b.WriteString(ln)
			}
		}
		b.WriteString("\n\n")

	case "ul", "ol":
		renderHTMLList(b, n, st, tag == "ol")

	case "li":
		// Standalone <li> outside <ul>/<ol>
		renderSingleListItem(b, n, st, false, 1, st.listDepth)

	case "a":
		href := htmlAttr(n, "href")
		var inner strings.Builder
		renderHTMLChildren(&inner, n, st)
		lbl := strings.TrimSpace(inner.String())
		if href == "" || href == "#" || strings.HasPrefix(strings.ToLower(href), "javascript:") {
			b.WriteString(lbl)
			return
		}
		if lbl == "" {
			b.WriteString(href)
			return
		}
		if strings.HasPrefix(lbl, "![") {
			b.WriteString(lbl)
			return
		}
		b.WriteByte('[')
		b.WriteString(lbl)
		b.WriteString("](")
		b.WriteString(href)
		b.WriteByte(')')

	case "img":
		src := htmlAttr(n, "src")
		if src == "" {
			return
		}
		alt := htmlAttr(n, "alt")
		if alt == "" {
			alt = htmlAttr(n, "title")
		}
		if alt == "" {
			alt = "图片"
		}
		alt = strings.NewReplacer("[", "", "]", "", "\r", "", "\n", "").Replace(alt)
		ensureSingleNewline(b)
		b.WriteString("![")
		b.WriteString(alt)
		b.WriteString("](")
		b.WriteString(src)
		b.WriteString(")\n")

	case "table":
		renderHTMLTable(b, n, st)

	case "span", "font":
		renderHTMLStyledSpan(b, n, st)

	case "div", "article", "section", "main", "header", "footer":
		if strings.Contains(strings.ToLower(htmlAttr(n, "class")), "code-block") {
			// Some rich editors wrap code blocks in <div class="...code-block...">
			if hasDescendantTag(n, "pre") {
				renderHTMLChildren(b, n, st)
				return
			}
		}
		var inner strings.Builder
		renderHTMLChildren(&inner, n, st)
		txt := strings.TrimSpace(inner.String())
		if txt == "" {
			return
		}
		if st.inTable {
			if b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
				b.WriteString(" ")
			}
			b.WriteString(txt)
			return
		}
		ensureBlankLine(b)
		b.WriteString(txt)
		b.WriteString("\n\n")

	default:
		renderHTMLChildren(b, n, st)
	}
}

func renderHTMLStyledSpan(b *strings.Builder, n *xhtml.Node, st htmlMDState) {
	if st.inPre || st.inCode {
		renderHTMLChildren(b, n, st)
		return
	}
	cls := strings.ToLower(htmlAttr(n, "class"))
	style := strings.ToLower(htmlAttr(n, "style"))
	isCodeSpan := strings.Contains(cls, "inline-code") || strings.Contains(cls, "ne-code") ||
		(strings.Contains(style, "font-family") && (strings.Contains(style, "monospace") || strings.Contains(style, "menlo") || strings.Contains(style, "consolas")))
	if isCodeSpan {
		var inner strings.Builder
		childSt := st
		childSt.inCode = true
		renderHTMLChildren(&inner, n, childSt)
		b.WriteString(formatInlineCode(inner.String()))
		return
	}
	isBold := !st.inStrong && (strings.Contains(style, "font-weight:bold") || strings.Contains(style, "font-weight: bold") ||
		strings.Contains(style, "font-weight:700") || strings.Contains(style, "font-weight: 700") ||
		strings.Contains(style, "font-weight:600") || strings.Contains(style, "font-weight: 600"))
	isItalic := !st.inEm && (strings.Contains(style, "font-style:italic") || strings.Contains(style, "font-style: italic"))
	isStrike := !st.inDel && (strings.Contains(style, "line-through"))

	if !isBold && !isItalic && !isStrike {
		renderHTMLChildren(b, n, st)
		return
	}
	var inner strings.Builder
	childSt := st
	if isBold {
		childSt.inStrong = true
	}
	if isItalic {
		childSt.inEm = true
	}
	if isStrike {
		childSt.inDel = true
	}
	renderHTMLChildren(&inner, n, childSt)
	res := inner.String()
	if isStrike {
		res = wrapInlineStyle(res, "~~")
	}
	if isItalic {
		res = wrapInlineStyle(res, "*")
	}
	if isBold {
		res = wrapInlineStyle(res, "**")
	}
	b.WriteString(res)
}

func renderHTMLList(b *strings.Builder, listNode *xhtml.Node, st htmlMDState, ordered bool) {
	if st.listDepth == 0 {
		ensureBlankLine(b)
	} else {
		ensureSingleNewline(b)
	}
	startNum := 1
	if ordered {
		if sv := htmlAttr(listNode, "start"); sv != "" {
			if n, err := strconv.Atoi(sv); err == nil && n > 0 {
				startNum = n
			}
		}
	}
	idx := startNum
	for c := listNode.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != xhtml.ElementNode {
			continue
		}
		tag := strings.ToLower(c.Data)
		if tag == "li" {
			itemOrdered := ordered
			if dl := strings.ToLower(htmlAttr(c, "data-list")); dl != "" {
				itemOrdered = (dl == "ordered")
			}
			extraIndent := 0
			if di := htmlAttr(c, "data-indent"); di != "" {
				if n, err := strconv.Atoi(di); err == nil && n > 0 {
					extraIndent = n
				}
			} else if m := reQuillIndent.FindStringSubmatch(htmlAttr(c, "class")); len(m) > 1 {
				if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
					extraIndent = n
				}
			}
			renderSingleListItem(b, c, st, itemOrdered, idx, st.listDepth+extraIndent)
			if itemOrdered {
				idx++
			}
		} else if tag == "ul" || tag == "ol" {
			subSt := st
			subSt.listDepth++
			renderHTMLList(b, c, subSt, tag == "ol")
		}
	}
	if st.listDepth == 0 {
		ensureBlankLine(b)
	}
}

func renderSingleListItem(b *strings.Builder, li *xhtml.Node, st htmlMDState, ordered bool, num int, depth int) {
	// Detect task checkbox (either <li data-list="checked|unchecked"> or leading <input type="checkbox">)
	chkPrefix := ""
	switch strings.ToLower(htmlAttr(li, "data-list")) {
	case "checked":
		chkPrefix = "[x] "
	case "unchecked":
		chkPrefix = "[ ] "
	}

	var leadBuf strings.Builder
	var nestedLists []*xhtml.Node
	var extraBlocks []string

	childSt := st
	childSt.listDepth = depth + 1

	for c := li.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode {
			ctag := strings.ToLower(c.Data)
			if ctag == "ul" || ctag == "ol" {
				nestedLists = append(nestedLists, c)
				continue
			}
			if ctag == "input" && strings.EqualFold(htmlAttr(c, "type"), "checkbox") {
				if hasHTMLAttr(c, "checked") {
					chkPrefix = "[x] "
				} else {
					chkPrefix = "[ ] "
				}
				continue
			}
			if ctag == "p" || ctag == "div" {
				var pBuf strings.Builder
				renderHTMLChildren(&pBuf, c, st)
				pTxt := strings.TrimSpace(pBuf.String())
				if pTxt == "" {
					continue
				}
				if strings.TrimSpace(leadBuf.String()) == "" {
					leadBuf.WriteString(pTxt)
				} else {
					extraBlocks = append(extraBlocks, pTxt)
				}
				continue
			}
		}
		renderHTMLNode(&leadBuf, c, st)
	}

	leadTxt := strings.TrimSpace(leadBuf.String())
	if leadTxt == "" && len(extraBlocks) == 0 && len(nestedLists) == 0 {
		return
	}
	ensureSingleNewline(b)
	indent := strings.Repeat("  ", depth)
	b.WriteString(indent)
	if ordered && chkPrefix == "" {
		b.WriteString(fmt.Sprintf("%d. ", num))
	} else {
		b.WriteString("- ")
		b.WriteString(chkPrefix)
	}
	b.WriteString(strings.ReplaceAll(leadTxt, "\n", "\n"+indent+"  "))
	for _, eb := range extraBlocks {
		b.WriteByte('\n')
		b.WriteString(indent)
		b.WriteString("  ")
		b.WriteString(strings.ReplaceAll(eb, "\n", "\n"+indent+"  "))
	}
	b.WriteByte('\n')
	for _, nl := range nestedLists {
		renderHTMLList(b, nl, childSt, strings.EqualFold(nl.Data, "ol"))
	}
}

func renderHTMLTable(b *strings.Builder, table *xhtml.Node, st htmlMDState) {
	var rows [][]string
	var collectRows func(*xhtml.Node)
	collectRows = func(n *xhtml.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != xhtml.ElementNode {
				continue
			}
			tag := strings.ToLower(c.Data)
			if tag == "tr" {
				var cells []string
				for cell := c.FirstChild; cell != nil; cell = cell.NextSibling {
					if cell.Type != xhtml.ElementNode {
						continue
					}
					ct := strings.ToLower(cell.Data)
					if ct == "th" || ct == "td" {
						var cb strings.Builder
						cellSt := st
						cellSt.inTable = true
						renderHTMLChildren(&cb, cell, cellSt)
						txt := strings.TrimSpace(reInlineSpace.ReplaceAllString(cb.String(), " "))
						txt = strings.ReplaceAll(txt, "|", `\|`)
						cells = append(cells, txt)
					}
				}
				if len(cells) > 0 {
					rows = append(rows, cells)
				}
			} else if tag == "thead" || tag == "tbody" || tag == "tfoot" {
				collectRows(c)
			}
		}
	}
	collectRows(table)
	if len(rows) == 0 {
		return
	}
	maxCols := 0
	for _, r := range rows {
		if len(r) > maxCols {
			maxCols = len(r)
		}
	}
	if maxCols == 0 {
		return
	}
	ensureBlankLine(b)
	writeRow := func(r []string) {
		b.WriteString("| ")
		for i := 0; i < maxCols; i++ {
			if i > 0 {
				b.WriteString(" | ")
			}
			if i < len(r) {
				b.WriteString(r[i])
			}
		}
		b.WriteString(" |\n")
	}
	writeRow(rows[0])
	b.WriteString("| ")
	for i := 0; i < maxCols; i++ {
		if i > 0 {
			b.WriteString(" | ")
		}
		b.WriteString("---")
	}
	b.WriteString(" |\n")
	for _, r := range rows[1:] {
		writeRow(r)
	}
	b.WriteByte('\n')
}

func detectPreLang(pre *xhtml.Node) string {
	for _, node := range []*xhtml.Node{pre, findFirstElementChild(pre, "code")} {
		if node == nil {
			continue
		}
		if dl := htmlAttr(node, "data-language"); dl != "" {
			return sanitizeCodeLang(dl)
		}
		if dl := htmlAttr(node, "data-lang"); dl != "" {
			return sanitizeCodeLang(dl)
		}
		if m := reCodeLangClass.FindStringSubmatch(htmlAttr(node, "class")); len(m) > 1 {
			return sanitizeCodeLang(m[1])
		}
	}
	return ""
}

func sanitizeCodeLang(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '+' || r == '#' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func findFirstElementChild(parent *xhtml.Node, tag string) *xhtml.Node {
	for c := parent.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode && strings.EqualFold(c.Data, tag) {
			return c
		}
	}
	return nil
}

func hasDescendantTag(parent *xhtml.Node, tag string) bool {
	for c := parent.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == xhtml.ElementNode {
			if strings.EqualFold(c.Data, tag) || hasDescendantTag(c, tag) {
				return true
			}
		}
	}
	return false
}

func hasHTMLAttr(n *xhtml.Node, key string) bool {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return true
		}
	}
	return false
}
