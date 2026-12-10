// Package inject runs a command with secrets in its environment
// (ARCHITECTURE.md §8, injected mode). Nothing is written to disk.
package inject

import (
	"sort"
	"strings"
)

// Environ merges overrides into base (KEY=value strings). Overrides win;
// the result is sorted for stable, testable output.
func Environ(base []string, overrides map[string]string) []string {
	m := make(map[string]string, len(base)+len(overrides))
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	for k, v := range overrides {
		m[k] = v
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}
