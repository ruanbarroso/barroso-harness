// File paste: copying a file in Finder/Explorer and pasting into the terminal
// delivers only its path as text (bracketed paste). pasteInput recognizes
// paths of existing files and attaches them: images like a screenshot
// ([Image N], sent to the model as image_url), any other file as a [File N]
// chip that expands to its path on submit, so the model can read it.
package cli

import (
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
)

const (
	maxPastedFiles = 32
	maxPastedImage = 20 << 20 // larger images go as a path only
)

func fileLabel(n int) string { return "[File " + strconv.Itoa(n) + "]" }

// isImagePath reports whether the extension is one imageMime knows.
func isImagePath(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

// pastedPaths returns the existing regular files a paste stands for, or nil
// when the text is anything else (every part must be a file).
func pastedPaths(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 16<<10 {
		return nil
	}
	var parts []string
	if strings.ContainsAny(s, "\r\n") {
		for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				parts = append(parts, l)
			}
		}
	} else if p, ok := regularFile(s); ok {
		return []string{p}
	} else {
		parts = splitShellWords(s)
	}
	if len(parts) == 0 || len(parts) > maxPastedFiles {
		return nil
	}
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		p, ok := regularFile(part)
		if !ok {
			return nil
		}
		out = append(out, p)
	}
	return out
}

// regularFile normalizes one pasted path (file:// URL, quotes, ~, escaped
// spaces) and reports whether it is an existing regular file.
func regularFile(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if len(p) >= 2 && (p[0] == '\'' || p[0] == '"') && p[len(p)-1] == p[0] {
		p = p[1 : len(p)-1]
	}
	if strings.HasPrefix(p, "file://") {
		u, err := url.Parse(p)
		if err != nil {
			return "", false
		}
		p = u.Path
		if goruntime.GOOS == "windows" {
			p = strings.TrimPrefix(p, "/")
		}
	} else if goruntime.GOOS != "windows" && strings.Contains(p, `\`) {
		p = unescapeShell(p)
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	if !filepath.IsAbs(p) {
		return "", false
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return filepath.Clean(p), true
}

// unescapeShell removes the backslashes terminals add before spaces and
// other special characters of a dropped/pasted path.
func unescapeShell(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// splitShellWords splits on unescaped, unquoted spaces (how a terminal pastes
// several files on one line). Quotes and backslashes are kept for regularFile.
func splitShellWords(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
			cur.WriteByte(c)
		case c == '\\' && goruntime.GOOS != "windows" && i+1 < len(s):
			cur.WriteByte(c)
			i++
			cur.WriteByte(s[i])
		case c == ' ':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// attachPaths puts pasted files into the prompt. Called with t.mu held.
func (t *screen) attachPaths(paths []string) {
	e := t.editor()
	for i, p := range paths {
		if i > 0 {
			e.Insert(" ")
		}
		if st, err := os.Stat(p); err == nil && isImagePath(p) && st.Size() <= maxPastedImage {
			t.imageCount++
			e.AddToken(token{kind: tokenImage, text: imageLabel(t.imageCount), path: p})
			continue
		}
		t.fileCount++
		e.AddToken(token{kind: tokenFile, text: fileLabel(t.fileCount), path: p})
	}
}

// filePathText is how an attached file reads in the message to the model.
func filePathText(p string) string {
	if strings.ContainsAny(p, " \t") {
		return strconv.Quote(p)
	}
	return p
}
