package pty

import (
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

type vtState int

const (
	vtGround vtState = iota
	vtEsc
	vtCSI
	vtOSC
	vtOSCEsc
	vtCharset
	vtStringST
	vtStringSTEsc
)

// wideTrail marks the second cell occupied by a double-width (CJK/emoji) character.
const wideTrail rune = 0

// VTScreen maintains a pure-Go VT100/ConPTY-compatible screen + scrollback buffer
// with East Asian wide-character width tracking, delayed auto-wrap (DECAWM), scroll
// regions (DECSTBM), and ConPTY CSI sequences (ECH/VPA/REP/SU/SD/IL/DL/ICH/DCH),
// so dormant snapshots and Tier-2 semantic extraction stay aligned with xterm.js.
type VTScreen struct {
	mu           sync.Mutex
	cols         int
	rows         int
	grid         [][]rune
	altGrid      [][]rune
	inAlt        bool
	scrollback   []string
	maxScroll    int
	cx, cy       int
	wrapPending  bool
	scrollTop    int
	scrollBot    int
	lastRune     rune
	savedX       int
	savedY       int
	savedWrap    bool
	state        vtState
	csiBuf       []byte
	oscBuf       []byte
	title        string
	utf8Pending  []byte
	lastUpdateAt int64
}

// NewVTScreen initializes a virtual terminal grid with bounded scrollback.
func NewVTScreen(cols, rows, maxScrollback int) *VTScreen {
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 36
	}
	if maxScrollback <= 0 {
		maxScrollback = 600
	}
	s := &VTScreen{
		cols:      cols,
		rows:      rows,
		maxScroll: maxScrollback,
		scrollTop: 0,
		scrollBot: rows - 1,
	}
	s.grid = makeGrid(cols, rows)
	return s
}

func makeRow(cols int) []rune {
	row := make([]rune, cols)
	for j := range row {
		row[j] = ' '
	}
	return row
}

func makeGrid(cols, rows int) [][]rune {
	g := make([][]rune, rows)
	for i := range g {
		g[i] = makeRow(cols)
	}
	return g
}

func gridRowToString(row []rune) string {
	var sb strings.Builder
	sb.Grow(len(row))
	for _, r := range row {
		if r == wideTrail {
			continue
		}
		sb.WriteRune(r)
	}
	return strings.TrimRight(sb.String(), " ")
}

// runeCellWidth returns the terminal display column width (0, 1, or 2) matching ConPTY & xterm.js Unicode 11.
func runeCellWidth(r rune) int {
	if r < 0x20 || r == 0x7f {
		return 0
	}
	if r < 0x7f {
		return 1
	}
	// Combining marks, format controls, variation selectors, ZWJ
	if r == 0x200d || (r >= 0xfe00 && r <= 0xfe0f) || (r >= 0xe0100 && r <= 0xe01ef) {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	// East Asian Wide & Fullwidth ranges (CJK Ideographs, Kana, Hangul, CJK punctuation/symbols, Fullwidth ASCII)
	switch {
	case r >= 0x1100 && r <= 0x115f,
		r == 0x2329 || r == 0x232a,
		r >= 0x2e80 && r <= 0x303e,
		r >= 0x3040 && r <= 0xa4cf,
		r >= 0xa960 && r <= 0xa97c,
		r >= 0xac00 && r <= 0xd7a3,
		r >= 0xf900 && r <= 0xfaff,
		r >= 0xfe10 && r <= 0xfe19,
		r >= 0xfe30 && r <= 0xfe6f,
		r >= 0xff01 && r <= 0xff60,
		r >= 0xffe0 && r <= 0xffe6,
		r >= 0x1b000 && r <= 0x1b0ff,
		r >= 0x1f004 && r <= 0x1f004,
		r >= 0x1f0cf && r <= 0x1f0cf,
		r >= 0x1f18e && r <= 0x1f18e,
		r >= 0x1f191 && r <= 0x1f19a,
		r >= 0x1f200 && r <= 0x1f251,
		r >= 0x1f300 && r <= 0x1f64f,
		r >= 0x1f680 && r <= 0x1f6ff,
		r >= 0x1f900 && r <= 0x1faff,
		r >= 0x20000 && r <= 0x2fffd,
		r >= 0x30000 && r <= 0x3fffd:
		return 2
	case r == 0x231a || r == 0x231b || (r >= 0x23e9 && r <= 0x23ec) || r == 0x23f0 || r == 0x23f3 ||
		r == 0x25fd || r == 0x25fe || r == 0x2614 || r == 0x2615 || (r >= 0x2648 && r <= 0x2653) ||
		r == 0x267f || r == 0x2693 || r == 0x26a1 || r == 0x26aa || r == 0x26ab ||
		r == 0x26bd || r == 0x26be || r == 0x26c4 || r == 0x26c5 || r == 0x26ce ||
		r == 0x26d4 || r == 0x26ea || r == 0x26f2 || r == 0x26f3 || r == 0x26f5 ||
		r == 0x26fa || r == 0x26fd || r == 0x2705 || r == 0x270a || r == 0x270b ||
		r == 0x2728 || r == 0x274c || r == 0x274e || (r >= 0x2753 && r <= 0x2755) ||
		r == 0x2757 || (r >= 0x2795 && r <= 0x2797) || r == 0x27b0 || r == 0x27bf ||
		r == 0x2b1b || r == 0x2b1c || r == 0x2b50 || r == 0x2b55:
		return 2
	default:
		return 1
	}
}

func repairWideTrailRow(row []rune) {
	if len(row) == 0 {
		return
	}
	if row[0] == wideTrail {
		row[0] = ' '
	}
	// If the last cell holds a wide lead rune whose trail was truncated on resize, clear it.
	if last := row[len(row)-1]; last != wideTrail && runeCellWidth(last) == 2 {
		row[len(row)-1] = ' '
	}
}

// Resize adjusts the virtual screen dimensions while preserving existing content.
func (s *VTScreen) Resize(cols, rows int) {
	if cols <= 0 || rows <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cols == s.cols && rows == s.rows {
		return
	}
	newGrid := makeGrid(cols, rows)
	copyRows := min(rows, s.rows)
	copyCols := min(cols, s.cols)
	for r := 0; r < copyRows; r++ {
		copy(newGrid[r][:copyCols], s.grid[r][:copyCols])
		repairWideTrailRow(newGrid[r])
	}
	s.grid = newGrid
	if s.altGrid != nil {
		newAlt := makeGrid(cols, rows)
		altCopyRows := min(rows, len(s.altGrid))
		for r := 0; r < altCopyRows; r++ {
			copy(newAlt[r][:min(cols, len(s.altGrid[r]))], s.altGrid[r][:min(cols, len(s.altGrid[r]))])
			repairWideTrailRow(newAlt[r])
		}
		s.altGrid = newAlt
	}
	s.cols = cols
	s.rows = rows
	s.scrollTop = 0
	s.scrollBot = rows - 1
	s.wrapPending = false
	if s.cx >= cols {
		s.cx = cols - 1
	}
	if s.cy >= rows {
		s.cy = rows - 1
	}
}

// Title returns the latest OSC 0/2 terminal title set by the CLI process.
func (s *VTScreen) Title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.title
}

// Write feeds raw PTY bytes into the virtual terminal state machine.
func (s *VTScreen) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var data []byte
	if len(s.utf8Pending) > 0 {
		data = append(append([]byte(nil), s.utf8Pending...), p...)
		s.utf8Pending = nil
	} else {
		data = p
	}

	i := 0
	for i < len(data) {
		b := data[i]
		switch s.state {
		case vtGround:
			switch b {
			case 0x1b: // ESC
				s.state = vtEsc
				i++
			case '\r':
				s.cx = 0
				s.wrapPending = false
				i++
			case '\n', 0x0b, 0x0c:
				s.wrapPending = false
				s.lineFeed()
				i++
			case '\b':
				s.wrapPending = false
				if s.cx > 0 {
					s.cx--
				}
				i++
			case '\t':
				s.wrapPending = false
				nextTab := ((s.cx / 8) + 1) * 8
				if nextTab >= s.cols {
					nextTab = s.cols - 1
				}
				s.cx = nextTab
				i++
			case 0x07, 0x00:
				i++
			default:
				if b < 0x20 {
					i++
					continue
				}
				if b < 0x80 {
					s.putRune(rune(b))
					i++
					continue
				}
				if !utf8.FullRune(data[i:]) {
					s.utf8Pending = append([]byte(nil), data[i:]...)
					return
				}
				r, sz := utf8.DecodeRune(data[i:])
				if r != utf8.RuneError || sz > 1 {
					s.putRune(r)
				}
				i += sz
			}
		case vtEsc:
			i++
			switch b {
			case '[':
				s.state = vtCSI
				s.csiBuf = s.csiBuf[:0]
			case ']':
				s.state = vtOSC
				s.oscBuf = s.oscBuf[:0]
			case 'P', '_', '^': // DCS / APC / PM string terminated by ST (ESC \ or 0x9c)
				s.state = vtStringST
			case '(', ')', '*', '+':
				s.state = vtCharset
			case '7':
				s.savedX, s.savedY, s.savedWrap = s.cx, s.cy, s.wrapPending
				s.state = vtGround
			case '8':
				s.cx, s.cy = min(s.savedX, s.cols-1), min(s.savedY, s.rows-1)
				s.wrapPending = s.savedWrap
				s.state = vtGround
			case 'D': // Index (IND)
				s.wrapPending = false
				s.lineFeed()
				s.state = vtGround
			case 'E': // Next Line (NEL)
				s.cx = 0
				s.wrapPending = false
				s.lineFeed()
				s.state = vtGround
			case 'M': // Reverse Index (RI)
				s.wrapPending = false
				if s.cy == s.scrollTop {
					s.scrollDownRegion(s.scrollTop, s.scrollBot, 1)
				} else if s.cy > 0 {
					s.cy--
				}
				s.state = vtGround
			case 'c': // Full reset (RIS)
				s.grid = makeGrid(s.cols, s.rows)
				s.cx, s.cy = 0, 0
				s.wrapPending = false
				s.scrollTop = 0
				s.scrollBot = s.rows - 1
				s.lastRune = 0
				s.state = vtGround
			default:
				s.state = vtGround
			}
		case vtCharset:
			i++
			s.state = vtGround
		case vtCSI:
			i++
			if b >= 0x40 && b <= 0x7e {
				s.execCSI(string(s.csiBuf), b)
				s.state = vtGround
			} else if len(s.csiBuf) < 64 {
				s.csiBuf = append(s.csiBuf, b)
			} else {
				s.state = vtGround
			}
		case vtOSC:
			i++
			if b == 0x07 {
				s.execOSC(string(s.oscBuf))
				s.state = vtGround
			} else if b == 0x1b {
				s.state = vtOSCEsc
			} else if len(s.oscBuf) < 512 {
				s.oscBuf = append(s.oscBuf, b)
			}
		case vtOSCEsc:
			i++
			if b == '\\' {
				s.execOSC(string(s.oscBuf))
			}
			s.state = vtGround
		case vtStringST:
			i++
			// Only terminate on 7-bit ESC \ or BEL (never raw 0x9c which collides with UTF-8 continuation bytes in CJK like 本/机/未/术!).
			if b == 0x1b {
				s.state = vtStringSTEsc
			} else if b == 0x07 {
				s.state = vtGround
			}
		case vtStringSTEsc:
			i++
			if b == '\\' {
				s.state = vtGround
			} else if b != 0x1b {
				s.state = vtStringST
			}
		}
	}
}

func (s *VTScreen) clearCellWide(row []rune, x int) {
	if x < 0 || x >= len(row) {
		return
	}
	if row[x] == wideTrail && x > 0 {
		row[x-1] = ' '
		row[x] = ' '
		return
	}
	if x+1 < len(row) && row[x+1] == wideTrail {
		row[x+1] = ' '
	}
	row[x] = ' '
}

func (s *VTScreen) putRune(r rune) {
	w := runeCellWidth(r)
	if w == 0 {
		return
	}
	s.lastRune = r

	if s.wrapPending {
		s.cx = 0
		s.wrapPending = false
		s.lineFeed()
	}
	if w == 2 && s.cols >= 2 && s.cx == s.cols-1 {
		// Wide rune doesn't fit in the last single column: blank last cell and wrap first.
		if s.cy >= 0 && s.cy < s.rows {
			s.clearCellWide(s.grid[s.cy], s.cx)
		}
		s.cx = 0
		s.lineFeed()
	}

	if s.cy >= 0 && s.cy < s.rows && s.cx >= 0 && s.cx < s.cols {
		row := s.grid[s.cy]
		s.clearCellWide(row, s.cx)
		if w == 2 && s.cx+1 < s.cols {
			s.clearCellWide(row, s.cx+1)
			row[s.cx] = r
			row[s.cx+1] = wideTrail
		} else {
			row[s.cx] = r
		}
	}

	if w == 2 && s.cols >= 2 {
		if s.cx+2 >= s.cols {
			s.cx = s.cols - 1
			s.wrapPending = true
		} else {
			s.cx += 2
		}
	} else {
		if s.cx+1 >= s.cols {
			s.cx = s.cols - 1
			s.wrapPending = true
		} else {
			s.cx++
		}
	}
}

func (s *VTScreen) scrollUpRegion(top, bot, n int) {
	if top < 0 {
		top = 0
	}
	if bot >= s.rows {
		bot = s.rows - 1
	}
	if top > bot || n <= 0 {
		return
	}
	if n > bot-top+1 {
		n = bot - top + 1
	}
	// Record scrollback when scrolling the full screen from top row 0
	if !s.inAlt && top == 0 && len(s.grid) > 0 {
		for k := 0; k < n; k++ {
			line := gridRowToString(s.grid[k])
			if line != "" || (len(s.scrollback) > 0 && s.scrollback[len(s.scrollback)-1] != "") {
				s.scrollback = append(s.scrollback, line)
				if len(s.scrollback) > s.maxScroll {
					s.scrollback = s.scrollback[len(s.scrollback)-s.maxScroll:]
				}
			}
		}
	}
	for r := top; r <= bot-n; r++ {
		s.grid[r] = s.grid[r+n]
	}
	for r := bot - n + 1; r <= bot; r++ {
		s.grid[r] = makeRow(s.cols)
	}
}

func (s *VTScreen) scrollDownRegion(top, bot, n int) {
	if top < 0 {
		top = 0
	}
	if bot >= s.rows {
		bot = s.rows - 1
	}
	if top > bot || n <= 0 {
		return
	}
	if n > bot-top+1 {
		n = bot - top + 1
	}
	for r := bot; r >= top+n; r-- {
		s.grid[r] = s.grid[r-n]
	}
	for r := top; r < top+n; r++ {
		s.grid[r] = makeRow(s.cols)
	}
}

func (s *VTScreen) lineFeed() {
	if s.cy == s.scrollBot {
		s.scrollUpRegion(s.scrollTop, s.scrollBot, 1)
		return
	}
	if s.cy < s.rows-1 {
		s.cy++
	}
}

func (s *VTScreen) execOSC(raw string) {
	if idx := strings.IndexByte(raw, ';'); idx > 0 {
		code := raw[:idx]
		if code == "0" || code == "2" {
			s.title = strings.TrimSpace(raw[idx+1:])
		}
	}
}

func (s *VTScreen) execCSI(params string, final byte) {
	private := strings.HasPrefix(params, "?")
	// Ignore CSI sequences with '>' / '<' / '=' prefix or space intermediate (e.g. cursor shape `CSI 2 q`)
	if strings.HasPrefix(params, ">") || strings.HasPrefix(params, "<") || strings.HasPrefix(params, "=") || strings.ContainsAny(params, " !\"#$%&'()*+,-./") {
		return
	}
	clean := strings.TrimPrefix(params, "?")
	parts := strings.Split(clean, ";")
	arg := func(idx, def int) int {
		if idx >= len(parts) || parts[idx] == "" {
			return def
		}
		v, err := strconv.Atoi(parts[idx])
		if err != nil {
			return def
		}
		return v
	}

	if private {
		// Alternate screen buffer switch (?1049h / ?1049l / ?47h / ?47l)
		if final == 'h' || final == 'l' {
			for _, p := range parts {
				if p == "1049" || p == "1047" || p == "47" {
					if final == 'h' && !s.inAlt {
						s.altGrid = s.grid
						s.grid = makeGrid(s.cols, s.rows)
						s.savedX, s.savedY, s.savedWrap = s.cx, s.cy, s.wrapPending
						s.cx, s.cy = 0, 0
						s.wrapPending = false
						s.scrollTop = 0
						s.scrollBot = s.rows - 1
						s.inAlt = true
					} else if final == 'l' && s.inAlt {
						if s.altGrid != nil {
							s.grid = s.altGrid
							s.altGrid = nil
						}
						s.cx, s.cy = min(s.savedX, s.cols-1), min(s.savedY, s.rows-1)
						s.wrapPending = s.savedWrap
						s.scrollTop = 0
						s.scrollBot = s.rows - 1
						s.inAlt = false
					}
				}
			}
		}
		return
	}

	switch final {
	case 'A': // CUU
		s.wrapPending = false
		s.cy = max(0, s.cy-max(1, arg(0, 1)))
	case 'B': // CUD
		s.wrapPending = false
		s.cy = min(s.rows-1, s.cy+max(1, arg(0, 1)))
	case 'C': // CUF
		s.wrapPending = false
		s.cx = min(s.cols-1, s.cx+max(1, arg(0, 1)))
	case 'D': // CUB
		s.wrapPending = false
		s.cx = max(0, s.cx-max(1, arg(0, 1)))
	case 'E': // CNL
		s.wrapPending = false
		s.cy = min(s.rows-1, s.cy+max(1, arg(0, 1)))
		s.cx = 0
	case 'F': // CPL
		s.wrapPending = false
		s.cy = max(0, s.cy-max(1, arg(0, 1)))
		s.cx = 0
	case 'G', '`': // CHA / HPA
		s.wrapPending = false
		s.cx = max(0, min(s.cols-1, arg(0, 1)-1))
	case 'd': // VPA (Vertical Position Absolute — emitted frequently by Windows ConPTY!)
		s.wrapPending = false
		s.cy = max(0, min(s.rows-1, arg(0, 1)-1))
	case 'H', 'f': // CUP / HVP
		s.wrapPending = false
		row := max(1, arg(0, 1)) - 1
		col := max(1, arg(1, 1)) - 1
		s.cy = max(0, min(s.rows-1, row))
		s.cx = max(0, min(s.cols-1, col))
	case 'X': // ECH (Erase Characters without moving cursor — emitted frequently by ConPTY!)
		s.wrapPending = false
		n := max(1, arg(0, 1))
		if s.cy >= 0 && s.cy < s.rows {
			row := s.grid[s.cy]
			end := min(s.cols, s.cx+n)
			for x := s.cx; x < end; x++ {
				s.clearCellWide(row, x)
			}
		}
	case 'b': // REP (Repeat preceding graphic character — emitted by ConPTY for rules/spaces!)
		if s.lastRune != 0 {
			n := min(max(1, arg(0, 1)), s.cols*2)
			r := s.lastRune
			for k := 0; k < n; k++ {
				s.putRune(r)
			}
		}
	case '@': // ICH (Insert blank characters)
		s.wrapPending = false
		n := max(1, arg(0, 1))
		if s.cy >= 0 && s.cy < s.rows && s.cx >= 0 && s.cx < s.cols {
			row := s.grid[s.cy]
			s.clearCellWide(row, s.cx)
			if n > s.cols-s.cx {
				n = s.cols - s.cx
			}
			copy(row[s.cx+n:], row[s.cx:s.cols-n])
			for x := s.cx; x < s.cx+n; x++ {
				row[x] = ' '
			}
			repairWideTrailRow(row)
		}
	case 'P': // DCH (Delete characters)
		s.wrapPending = false
		n := max(1, arg(0, 1))
		if s.cy >= 0 && s.cy < s.rows && s.cx >= 0 && s.cx < s.cols {
			row := s.grid[s.cy]
			s.clearCellWide(row, s.cx)
			if n > s.cols-s.cx {
				n = s.cols - s.cx
			}
			copy(row[s.cx:], row[s.cx+n:])
			for x := s.cols - n; x < s.cols; x++ {
				row[x] = ' '
			}
			repairWideTrailRow(row)
		}
	case 'L': // IL (Insert Lines within scroll region)
		s.wrapPending = false
		if s.cy >= s.scrollTop && s.cy <= s.scrollBot {
			s.scrollDownRegion(s.cy, s.scrollBot, max(1, arg(0, 1)))
		}
	case 'M': // DL (Delete Lines within scroll region)
		s.wrapPending = false
		if s.cy >= s.scrollTop && s.cy <= s.scrollBot {
			s.scrollUpRegion(s.cy, s.scrollBot, max(1, arg(0, 1)))
		}
	case 'S': // SU (Scroll Up)
		s.wrapPending = false
		s.scrollUpRegion(s.scrollTop, s.scrollBot, max(1, arg(0, 1)))
	case 'T': // SD (Scroll Down)
		s.wrapPending = false
		s.scrollDownRegion(s.scrollTop, s.scrollBot, max(1, arg(0, 1)))
	case 'r': // DECSTBM (Set Top and Bottom Margins)
		s.wrapPending = false
		top := max(1, arg(0, 1)) - 1
		bot := arg(1, s.rows) - 1
		if bot < 0 || bot >= s.rows {
			bot = s.rows - 1
		}
		if top < bot {
			s.scrollTop = top
			s.scrollBot = bot
		} else {
			s.scrollTop = 0
			s.scrollBot = s.rows - 1
		}
		s.cx, s.cy = 0, 0
	case 'J': // ED
		s.wrapPending = false
		mode := arg(0, 0)
		switch mode {
		case 0: // cursor to end
			if s.cy >= 0 && s.cy < s.rows {
				for x := s.cx; x < s.cols; x++ {
					s.clearCellWide(s.grid[s.cy], x)
				}
			}
			for y := s.cy + 1; y < s.rows; y++ {
				s.grid[y] = makeRow(s.cols)
			}
		case 1: // start to cursor
			for y := 0; y < s.cy && y < s.rows; y++ {
				s.grid[y] = makeRow(s.cols)
			}
			if s.cy >= 0 && s.cy < s.rows {
				for x := 0; x <= s.cx && x < s.cols; x++ {
					s.clearCellWide(s.grid[s.cy], x)
				}
			}
		case 2, 3: // entire screen
			s.grid = makeGrid(s.cols, s.rows)
		}
	case 'K': // EL
		s.wrapPending = false
		mode := arg(0, 0)
		if s.cy < 0 || s.cy >= s.rows {
			return
		}
		switch mode {
		case 0:
			for x := s.cx; x < s.cols; x++ {
				s.clearCellWide(s.grid[s.cy], x)
			}
		case 1:
			for x := 0; x <= s.cx && x < s.cols; x++ {
				s.clearCellWide(s.grid[s.cy], x)
			}
		case 2:
			s.grid[s.cy] = makeRow(s.cols)
		}
	case 's':
		s.savedX, s.savedY, s.savedWrap = s.cx, s.cy, s.wrapPending
	case 'u':
		s.cx, s.cy = min(s.savedX, s.cols-1), min(s.savedY, s.rows-1)
		s.wrapPending = s.savedWrap
	}
}

// Lines returns the combined scrollback + active visible screen lines (trailing empty lines trimmed).
func (s *VTScreen) Lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.scrollback)+len(s.grid))
	out = append(out, s.scrollback...)
	for _, row := range s.grid {
		out = append(out, gridRowToString(row))
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// PlainText renders up to maxLines trailing lines of clean readable text.
func (s *VTScreen) PlainText(maxLines int) string {
	lines := s.Lines()
	if maxLines > 0 && len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

// TailLines returns the last n non-empty lines from the current visible screen.
func (s *VTScreen) TailLines(n int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var nonEmpty []string
	for _, row := range s.grid {
		line := strings.TrimSpace(gridRowToString(row))
		if line != "" {
			nonEmpty = append(nonEmpty, line)
		}
	}
	if n > 0 && len(nonEmpty) > n {
		nonEmpty = nonEmpty[len(nonEmpty)-n:]
	}
	return nonEmpty
}
