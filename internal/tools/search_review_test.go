package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func runSpec(sp Spec, cwd, args string) (string, error) {
	return sp.Exec(context.Background(), cwd, json.RawMessage(args))
}

func TestGrepIsCaseSensitiveByDefault(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("Hello\nhello\n"), 0o644)
	out, err := runSpec(specGrep(), dir, `{"pattern":"hello"}`)
	if err != nil || strings.Contains(out, "Hello") || !strings.Contains(out, "a.txt:2: hello") {
		t.Fatalf("default: %q %v", out, err)
	}
	out, _ = runSpec(specGrep(), dir, `{"pattern":"hello","caseSensitive":false}`)
	if !strings.Contains(out, "Hello") {
		t.Fatalf("insensitive: %q", out)
	}
}

func TestSearchNeverClaimsNoMatchForWhatItDidNotSearch(t *testing.T) {
	dir := t.TempDir()
	big := append([]byte("needle\n"), make([]byte, maxSearchFileSize)...)
	os.WriteFile(filepath.Join(dir, "big.log"), big, 0o644)
	os.WriteFile(filepath.Join(dir, "bin"), []byte("needle\x00"), 0o644)
	for _, p := range []string{"big.log", "bin"} {
		if out, err := runSpec(specGrep(), dir, `{"pattern":"needle","path":"`+p+`"}`); err == nil {
			t.Fatalf("%s: %q", p, out)
		}
	}
	out, err := runSpec(specGrep(), dir, `{"pattern":"needle"}`)
	if err != nil || !strings.Contains(out, "2 file(s) not searched") {
		t.Fatalf("walk: %q %v", out, err)
	}
	for _, c := range []struct {
		sp   Spec
		args string
	}{{specGrep(), `{"pattern":"x","include":"*.{go,md}"}`}, {specGlob(), `{"pattern":"**/*.{go,md}"}`}} {
		if out, err := runSpec(c.sp, dir, c.args); err == nil || !strings.Contains(err.Error(), "brace") {
			t.Fatalf("%s: %q %v", c.args, out, err)
		}
	}
}

func TestSearchFollowsSymlinkedRoot(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "real"), 0o755)
	os.WriteFile(filepath.Join(dir, "real", "a.go"), []byte("needle\n"), 0o644)
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if out, err := runSpec(specGrep(), dir, `{"pattern":"needle","path":"link"}`); err != nil || !strings.Contains(out, "a.go:1") {
		t.Fatalf("grep: %q %v", out, err)
	}
	if out, err := runSpec(specGlob(), dir, `{"pattern":"*.go","path":"link"}`); err != nil || !strings.Contains(out, "a.go") {
		t.Fatalf("glob: %q %v", out, err)
	}
}

func TestReadStatesWhatItDelivered(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	for i := 1; i <= 2000; i++ {
		fmt.Fprintf(&sb, "%s\n", strings.Repeat("a", 100))
	}
	os.WriteFile(filepath.Join(dir, "f"), []byte(sb.String()), 0o644)
	out, err := runSpec(specFileRead(), dir, `{"path":"f"}`)
	if err != nil || len(out) > outputCap {
		t.Fatal(len(out), err)
	}
	var first, last, total int
	fmt.Sscanf(out, "lines %d–%d of %d", &first, &last, &total)
	if last >= 2000 || total != 2000 || !strings.Contains(out, fmt.Sprintf("\n%d: aaa", last)) ||
		strings.Contains(out, fmt.Sprintf("\n%d: ", last+1)) || !strings.Contains(out, fmt.Sprintf("offset=%d", last+1)) {
		t.Fatalf("range %d-%d of %d: %q", first, last, total, out[len(out)-200:])
	}
	os.WriteFile(filepath.Join(dir, "long"), []byte("x\na"+strings.Repeat("é", 600)+"\n"), 0o644)
	out, _ = runSpec(specFileRead(), dir, `{"path":"long"}`)
	if !utf8.ValidString(out) || !strings.Contains(out, "[line(s) 2 truncated to 512 bytes") {
		t.Fatalf("long line: %q", out)
	}
}
