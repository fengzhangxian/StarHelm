package sysutil

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// MergePATHLists merges multiple OS path-list strings (separated by sep) while preserving priority order and deduplicating.
func MergePATHLists(sep string, lists ...string) string {
	if sep == "" {
		sep = string(os.PathListSeparator)
	}
	seen := make(map[string]bool, 32)
	var out []string
	for _, list := range lists {
		for _, part := range strings.Split(list, sep) {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			key := p
			if sep == ";" {
				key = strings.ToLower(filepath.Clean(p))
			} else {
				key = filepath.Clean(p)
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}

// discoverNvmNodeBins returns existing ~/.nvm/versions/node/*/bin directories sorted newest-version first.
func discoverNvmNodeBins(home string) []string {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	base := filepath.Join(home, ".nvm", "versions", "node")
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) == 0 {
		return nil
	}
	type verDir struct {
		name string
		maj  int
		min  int
		pat  int
		bin  string
	}
	var found []verDir
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		bin := filepath.Join(base, e.Name(), "bin")
		if st, err := os.Stat(bin); err != nil || !st.IsDir() {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(e.Name()), "v"), ".")
		maj, minV, pat := 0, 0, 0
		if len(parts) > 0 {
			maj, _ = strconv.Atoi(parts[0])
		}
		if len(parts) > 1 {
			minV, _ = strconv.Atoi(parts[1])
		}
		if len(parts) > 2 {
			pat, _ = strconv.Atoi(parts[2])
		}
		found = append(found, verDir{name: e.Name(), maj: maj, min: minV, pat: pat, bin: bin})
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].maj != found[j].maj {
			return found[i].maj > found[j].maj
		}
		if found[i].min != found[j].min {
			return found[i].min > found[j].min
		}
		if found[i].pat != found[j].pat {
			return found[i].pat > found[j].pat
		}
		return found[i].name > found[j].name
	})
	out := make([]string, 0, len(found))
	for _, f := range found {
		out = append(out, f.bin)
	}
	return out
}
