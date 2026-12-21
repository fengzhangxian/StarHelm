//go:build !windows

package app

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

type systemFontInfo struct {
	Name string `json:"name"`
	Mono bool   `json:"mono"`
}

var (
	sysFontsOnce  sync.Once
	sysFontsCache []systemFontInfo
)

func listSystemFonts() []systemFontInfo {
	sysFontsOnce.Do(func() {
		var dirs []string
		home, _ := os.UserHomeDir()
		if runtime.GOOS == "darwin" {
			dirs = []string{"/System/Library/Fonts", "/Library/Fonts"}
			if home != "" {
				dirs = append(dirs, filepath.Join(home, "Library", "Fonts"))
			}
		} else {
			dirs = []string{"/usr/share/fonts", "/usr/local/share/fonts"}
			if home != "" {
				dirs = append(dirs, filepath.Join(home, ".local", "share", "fonts"), filepath.Join(home, ".fonts"))
			}
		}
		seen := map[string]bool{}
		for _, root := range dirs {
			_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return nil
				}
				ext := strings.ToLower(filepath.Ext(d.Name()))
				if ext != ".ttf" && ext != ".otf" && ext != ".ttc" {
					return nil
				}
				base := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
				if idx := strings.IndexAny(base, "-_"); idx > 0 {
					base = base[:idx]
				}
				base = strings.TrimSpace(base)
				if base != "" && !strings.HasPrefix(base, ".") {
					seen[base] = true
				}
				return nil
			})
		}
		out := make([]systemFontInfo, 0, len(seen))
		for name := range seen {
			low := strings.ToLower(name)
			isMono := strings.Contains(low, "mono") || strings.Contains(low, "code") || low == "menlo" || low == "consolas"
			out = append(out, systemFontInfo{Name: name, Mono: isMono})
		}
		sort.Slice(out, func(i, j int) bool {
			return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
		})
		sysFontsCache = out
	})
	cp := make([]systemFontInfo, len(sysFontsCache))
	copy(cp, sysFontsCache)
	return cp
}
