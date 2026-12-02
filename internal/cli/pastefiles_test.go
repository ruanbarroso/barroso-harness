package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPasteFilePaths(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "shot.png")
	doc := filepath.Join(dir, "my notes.pdf")
	for _, p := range []string{img, doc} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sc := &screen{out: &strings.Builder{}}

	// An image path attaches like a screenshot.
	sc.pasteInput("file://" + img)
	if got := sc.editor().Text(); got != "[Image 1]" {
		t.Fatalf("box = %q", got)
	}
	_, sent, imgs := sc.takeInput()
	if len(imgs) != 1 || imgs[0] != img || sent != "[Image 1]" {
		t.Fatalf("sent = %q imgs = %v", sent, imgs)
	}

	// Another file becomes a [File N] chip that expands to its path (escaped space).
	sc.pasteInput(strings.ReplaceAll(doc, " ", `\ `))
	if got := sc.editor().Text(); got != "[File 1]" {
		t.Fatalf("box = %q", got)
	}
	_, sent, imgs = sc.takeInput()
	if len(imgs) != 0 || sent != `"`+doc+`"` {
		t.Fatalf("sent = %q imgs = %v", sent, imgs)
	}

	// Several files, newline separated.
	sc.pasteInput(img + "\n" + doc)
	if got := sc.editor().Text(); got != "[Image 1] [File 1]" {
		t.Fatalf("box = %q", got)
	}
	sc.takeInput()

	// Ordinary text and missing files stay text.
	sc.pasteInput("/no/such/file.png")
	if got := sc.editor().Text(); got != "/no/such/file.png" {
		t.Fatalf("box = %q", got)
	}
}

// A message that starts with an absolute path is text, not an unknown command.
func TestIsSlashCommand(t *testing.T) {
	for word, want := range map[string]bool{
		"/help": true, "/model": true, "/": true,
		"/Users/gabriel/Downloads/design.html": false, "/tmp/a": false,
		"hello": false,
	} {
		if got := isSlashCommand(word); got != want {
			t.Errorf("isSlashCommand(%q) = %v, want %v", word, got, want)
		}
	}
}
