// Prompt history that survives restarts. The in-memory list behind the Up/Down
// keys started empty on every launch, so a prompt sent yesterday could never be
// recalled. Prompts are appended to one JSON string per line (a prompt may hold
// line breaks, so a plain text file would not round-trip).
package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/ruanbarroso/barroso-harness/internal/config"
)

// historyLimit caps the entries loaded at startup and the entries kept when the
// file is compacted.
const historyLimit = 500

// historyPath is the file holding the persistent prompt history.
func historyPath() string { return filepath.Join(config.Dir(), "prompt_history.jsonl") }

// persistableText is what a history entry is stored as: pasted blocks are
// expanded back to their text, because their body lives only in memory. An
// entry with image or file attachments is not stored (the files may be gone),
// and neither is an empty one. ok is false for those.
func persistableText(h historyEntry) (string, bool) {
	e := newEditor()
	e.toks = append([]token(nil), h.toks...)
	e.lines = splitRunes(h.text)
	for _, tk := range e.AllTokens() {
		if tk.kind != tokenPasted && tk.kind != tokenFile {
			return "", false
		}
	}
	s := strings.TrimSpace(e.Expand())
	return s, s != ""
}

// loadHistory reads the last historyLimit prompts, oldest first. A missing or
// damaged file yields whatever could be read: history is a convenience and must
// never stop bh from starting.
func loadHistory(path string) []historyEntry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []historyEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for sc.Scan() {
		var s string
		if json.Unmarshal(sc.Bytes(), &s) != nil || s == "" {
			continue
		}
		out = append(out, historyEntry{text: s})
	}
	if len(out) > historyLimit {
		out = out[len(out)-historyLimit:]
	}
	return out
}

// appendHistory stores one prompt. Errors are ignored for the same reason
// loadHistory ignores them.
func appendHistory(path string, h historyEntry) {
	s, ok := persistableText(h)
	if !ok {
		return
	}
	line, err := json.Marshal(s)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
	trimHistoryFile(path)
}

// trimHistoryFile keeps the file from growing forever: once it passes 256 KiB
// it is rewritten with the newest historyLimit entries.
func trimHistoryFile(path string) {
	st, err := os.Stat(path)
	if err != nil || st.Size() < 256*1024 {
		return
	}
	all := loadHistory(path)
	var sb strings.Builder
	for _, h := range all {
		b, _ := json.Marshal(h.text)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, []byte(sb.String()), 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}
