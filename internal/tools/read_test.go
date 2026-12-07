package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readTool(t *testing.T) Spec {
	t.Helper()
	for _, s := range SpecsBuiltins() {
		if s.Name == "read" {
			return s
		}
	}
	t.Fatal("read is not in the catalog")
	return Spec{}
}

// Regression (session bh-20261023110329-0a62): read dumped a PNG as text
// lines, and two reads of it filled a 250k-token window. Now the image goes
// to a separate vision call and only its text answer reaches the result.
func TestReadImageGoesThroughVisionCall(t *testing.T) {
	dir := t.TempDir()
	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), make([]byte, 4096)...)
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), png, 0o644); err != nil {
		t.Fatal(err)
	}
	var gotPath, gotPrompt string
	ctx := WithVision(context.Background(), func(_ context.Context, path, mime, prompt string) (string, error) {
		gotPath, gotPrompt = path, prompt
		return "a red button", nil
	})
	out, err := readTool(t).Exec(ctx, dir, json.RawMessage(`{"path":"shot.png","prompt":"what is on it?"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != filepath.Join(dir, "shot.png") || gotPrompt != "what is on it?" {
		t.Fatalf("vision got %q %q", gotPath, gotPrompt)
	}
	if !strings.Contains(out, "a red button") || strings.Contains(out, "PNG\r") || len(out) > 400 {
		t.Fatalf("unexpected result: %q", out)
	}
}

func TestReadImageFailureIsAToolError(t *testing.T) {
	dir := t.TempDir()
	png := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), make([]byte, 64)...)
	os.WriteFile(filepath.Join(dir, "a.png"), png, 0o644)
	args := json.RawMessage(`{"path":"a.png"}`)

	failing := WithVision(context.Background(), func(context.Context, string, string, string) (string, error) {
		return "", errors.New("provider HTTP 400: image too large")
	})
	if _, err := readTool(t).Exec(failing, dir, args); err == nil || !strings.Contains(err.Error(), "image too large") || !strings.Contains(err.Error(), "not added to the conversation") {
		t.Fatalf("want a descriptive tool error, got %v", err)
	}
	panicking := WithVision(context.Background(), func(context.Context, string, string, string) (string, error) { panic("boom") })
	if _, err := readTool(t).Exec(panicking, dir, args); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("a panic in the vision call must become a tool error, got %v", err)
	}
	if _, err := readTool(t).Exec(context.Background(), dir, args); err == nil {
		t.Fatal("no vision available must be an error, not a dump")
	}
}

func TestReadRefusesOtherBinary(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.bin"), []byte("ab\x00\x01\x02cd"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := readTool(t).Exec(nil, dir, json.RawMessage(`{"path":"a.bin"}`)); err == nil {
		t.Fatalf("binary read should fail, got %q", out)
	}
}

// Text whose 8 KiB sample ends inside a multi-byte rune is still text.
func TestReadTextWithRuneAtSampleEdge(t *testing.T) {
	dir := t.TempDir()
	text := strings.Repeat("a", 8<<10-1) + "é\nsegunda linha\n"
	if err := os.WriteFile(filepath.Join(dir, "t.txt"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := readTool(t).Exec(nil, dir, json.RawMessage(`{"path":"t.txt"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "2: segunda linha") {
		t.Fatalf("text file not read as text: %q", out[:80])
	}
}
