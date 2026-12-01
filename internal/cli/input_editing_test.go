package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func editorWith(text string) *editor {
	e := newEditor()
	e.Insert(text)
	return e
}

// Shift+arrows grow a selection from a fixed anchor and shrink it back.
func TestSelectionExtendAndShrink(t *testing.T) {
	e := editorWith("hello world")
	e.BufferStart()
	e.Extend(e.Right)
	e.Extend(e.Right)
	e.Extend(e.Right)
	if got := e.SelectedText(); got != "hel" {
		t.Fatalf("selected %q, want hel", got)
	}
	e.Extend(e.Left)
	if got := e.SelectedText(); got != "he" {
		t.Fatalf("after shrinking: %q, want he", got)
	}
	e.Extend(e.Left)
	e.Extend(e.Left)
	if e.HasSelection() {
		t.Fatal("back at the anchor there is no selection")
	}
}

// A selection made backwards (caret before the anchor) reads the same.
func TestSelectionBackwardsAcrossLines(t *testing.T) {
	e := editorWith("one\ntwo\nthree")
	e.Extend(e.BufferStart)
	if got := e.SelectedText(); got != "one\ntwo\nthree" {
		t.Fatalf("selected %q", got)
	}
}

func TestSelectAllAndTypeReplaces(t *testing.T) {
	e := editorWith("old text\nsecond")
	e.SelectAll()
	if e.SelectedText() != "old text\nsecond" {
		t.Fatalf("select all = %q", e.SelectedText())
	}
	e.Insert("new")
	if e.Text() != "new" || e.HasSelection() {
		t.Fatalf("typing over a selection: %q (sel=%v)", e.Text(), e.HasSelection())
	}
	// One undo step restores the whole replaced text.
	e.Undo()
	if e.Text() != "old text\nsecond" {
		t.Fatalf("undo = %q", e.Text())
	}
}

func TestSelectionBackspaceDeleteAndWordDelete(t *testing.T) {
	for _, del := range []struct {
		name string
		f    func(e *editor)
	}{
		{"backspace", func(e *editor) { e.Backspace() }},
		{"delete", func(e *editor) { e.DeleteForward() }},
		{"ctrl+w", func(e *editor) { e.DeleteWordBack() }},
		{"ctrl+k", func(e *editor) { e.DeleteToLineEnd() }},
		{"ctrl+u", func(e *editor) { e.DeleteToLineStart() }},
	} {
		e := editorWith("abc def ghi")
		e.BufferStart()
		e.Extend(func() { e.setRuneOffset(7) }) // selects "abc def"
		del.f(e)
		if e.Text() != " ghi" {
			t.Errorf("%s over a selection left %q, want %q", del.name, e.Text(), " ghi")
		}
	}
}

// Left/Right collapse to the edge of the selection instead of moving one rune.
func TestSelectionCollapse(t *testing.T) {
	e := editorWith("abcdef")
	e.setRuneOffset(1)
	e.Extend(func() { e.setRuneOffset(4) })
	if !e.Collapse(false) || e.absCaret() != 1 {
		t.Fatalf("collapse left: caret %d", e.absCaret())
	}
	e.setRuneOffset(1)
	e.Extend(func() { e.setRuneOffset(4) })
	if !e.Collapse(true) || e.absCaret() != 4 {
		t.Fatalf("collapse right: caret %d", e.absCaret())
	}
	if e.Collapse(true) {
		t.Fatal("without a selection the key must move the caret")
	}
}

// editKey wires the shift chords; ctrl+a style moves drop the selection.
func TestEditKeySelectionChords(t *testing.T) {
	sc := &screen{out: &strings.Builder{}}
	sc.editor().Insert("hello world")
	sc.editKey("shift+home")
	if got := sc.editor().SelectedText(); got != "hello world" {
		t.Fatalf("shift+home selected %q", got)
	}
	sc.editKey("ctrl+a")
	if sc.editor().HasSelection() {
		t.Fatal("ctrl+a must drop the selection")
	}
	sc.editKey("ctrl+shift+left")
	if got := sc.editor().SelectedText(); got != "" && !strings.HasPrefix("hello world", got) {
		t.Fatalf("unexpected selection %q", got)
	}
	sc.editKey("super+a")
	if sc.editor().SelectedText() != "hello world" {
		t.Fatal("cmd+a must select everything")
	}
}

// A mouse drag inside the box selects, and the selected cells are painted.
func TestBoxMouseDragSelects(t *testing.T) {
	colorsOn = true
	defer func() { colorsOn = false }()
	sc, sb := newTestScreen(t, 100, 30, panelState{model: "m"})
	sc.editor().Insert("select this text")
	f := sc.frameFor()
	if !sc.boxPress(f.boxTextRow, f.textCol+7) {
		t.Fatal("press inside the box text must start a box selection")
	}
	if !sc.boxDrag(f.boxTextRow, f.textCol+11) {
		t.Fatal("drag must extend the box selection")
	}
	if got := sc.editor().SelectedText(); got != "this" {
		t.Fatalf("dragged selection = %q", got)
	}
	sb.Reset()
	sc.drawLocked()
	if !strings.Contains(sb.String(), bgSelection+fgSelected+"this"+reset) {
		t.Fatal("the selected cells must be painted with the selection colours")
	}
	if !sc.boxRelease() || sc.boxRelease() {
		t.Fatal("release must end the drag exactly once")
	}
	// A plain click drops the selection.
	sc.clickBox(f.boxTextRow, f.textCol+1)
	if sc.editor().HasSelection() {
		t.Fatal("a click must clear the selection")
	}
}

// A masked answer is never painted as a selection.
func TestMaskedBoxSelectionNotPainted(t *testing.T) {
	sc := &screen{out: &strings.Builder{}}
	sc.editor().Insert("secret")
	sc.editor().SelectAll()
	if got := sc.paintBoxSelection("••••••", boxSeg{0, 0, 6}, true); got != "••••••" {
		t.Fatalf("masked row = %q", got)
	}
}

// "\" + Enter is a line break, an escaped backslash is not.
func TestBackslashNewline(t *testing.T) {
	e := editorWith("first line\\")
	if !e.BackslashNewline() {
		t.Fatal("trailing backslash + Enter must break the line")
	}
	e.Insert("second")
	if e.Text() != "first line\nsecond" {
		t.Fatalf("text = %q", e.Text())
	}
	if e := editorWith("no slash"); e.BackslashNewline() {
		t.Fatal("no backslash, no line break")
	}
	// the backslash in the middle of a line, caret after it, also counts
	e = editorWith("ab\\cd")
	e.setRuneOffset(3)
	if !e.BackslashNewline() || e.Text() != "ab\ncd" {
		t.Fatalf("mid-line = %q", e.Text())
	}
}

func TestHistoryPersistsAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "prompt_history.jsonl")
	if got := loadHistory(path); len(got) != 0 {
		t.Fatalf("missing file should load empty, got %v", got)
	}
	appendHistory(path, historyEntry{text: "first"})
	appendHistory(path, historyEntry{text: "multi\nline \"quoted\""})
	appendHistory(path, historyEntry{text: "   "}) // blank: not stored
	appendHistory(path, historyEntry{text: "with image [Image 1]", toks: []token{{kind: tokenImage, text: "[Image 1]", path: "x.png"}}})
	got := loadHistory(path)
	if len(got) != 2 || got[0].text != "first" || got[1].text != "multi\nline \"quoted\"" {
		t.Fatalf("history = %#v", got)
	}
}

// A pasted block is stored expanded: its body lives only in memory.
func TestHistoryStoresPastedBlockExpanded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.jsonl")
	sc := &screen{out: &strings.Builder{}}
	sc.pasteInput("a\nb\nc")
	entry, _, _ := sc.takeInput()
	appendHistory(path, entry)
	got := loadHistory(path)
	if len(got) != 1 || got[0].text != "a\nb\nc" {
		t.Fatalf("history = %#v", got)
	}
}

func TestHistoryKeepsOnlyTheLastEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.jsonl")
	var sb strings.Builder
	for i := 0; i < historyLimit+10; i++ {
		sb.WriteString("\"p" + itoa(i) + "\"\n")
	}
	sb.WriteString("not json\n")
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	got := loadHistory(path)
	if len(got) != historyLimit || got[0].text != "p10" {
		t.Fatalf("len=%d first=%q", len(got), got[0].text)
	}
}

// Modified Enter, as the enhanced-keys protocols send it.
func TestDecodeEnhancedEnterAndSuper(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[13;5u":     "newline",  // ctrl+enter (kitty)
		"\x1b[13;9u":     "newline",  // cmd+enter (kitty)
		"\x1b[13;2u":     "newline",  // shift+enter
		"\x1b[27;5;13~":  "newline",  // ctrl+enter (modifyOtherKeys)
		"\x1b[27;2;13~":  "newline",  // shift+enter (modifyOtherKeys)
		"\x1b[106;5u":    "newline",  // ctrl+j (kitty)
		"\x1b[97;9u":     "super+a",  // cmd+a
		"\x1b[99;9u":     "super+c",  // cmd+c
		"\x1b[1;10A":     "super+shift+up",
		"\x1b[1;2D":      "shift+left",
		"\x1b[1;6H":      "ctrl+shift+home",
		"\x1b[118;5u":    "pasteimage", // ctrl+v
		"\x1b[1;65D":     "left",       // only a lock bit set
		"\x1b[13;129u":   "enter",      // only a lock bit set
	} {
		if got := strings.Join(decode(in), ","); got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}
