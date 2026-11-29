package tui

import (
	"strings"
)

// validRefName approximates `git check-ref-format --branch` without spawning
// git, for live validation while typing. The pool re-validates with git.
func validRefName(name string) bool {
	if name == "" || name == "@" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") ||
		strings.Contains(name, "..") || strings.Contains(name, "//") || strings.Contains(name, "@{") {
		return false
	}
	for _, c := range name {
		if c < 0x20 || c == 0x7f || strings.ContainsRune(" ~^:?*[\\", c) {
			return false
		}
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// pageStep is how many rows page up and page down move.
const pageStep = 10

// gutter lays lines out in exactly w×h cells, inside a two-cell gutter on
// either side.
func gutter(lines []string, w, h int) string {
	out := make([]string, h)
	for i := range out {
		out[i] = "  " + pad(at(lines, i), w-4) + "  "
	}
	return strings.Join(out, "\n")
}

// at is lines[i], or an empty line past the end.
func at(lines []string, i int) string {
	if i < len(lines) {
		return lines[i]
	}
	return ""
}

// shortRef drops the remote from a ref: origin/main → main.
func shortRef(ref string) string {
	if i := strings.LastIndexByte(ref, '/'); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
