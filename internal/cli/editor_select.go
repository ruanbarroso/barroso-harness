// Text selection in the prompt box. The selection is an anchor (an absolute
// rune offset) plus the caret: the selected span is whatever lies between them.
// Storing the anchor as an offset, instead of a row/column pair, keeps the span
// valid when the caret crosses lines, and selRange clamps it when an edit that
// bypassed this file left the anchor past the end of the buffer.
package cli

// total is the buffer length in runes, counting one rune per line break (the
// same unit absCaret uses).
func (e *editor) total() int {
	n := len(e.lines) - 1
	for _, l := range e.lines {
		n += len(l)
	}
	return n
}

// selRange returns the selected span as absolute offsets [lo, hi). ok is false
// when nothing is selected (no anchor, or the anchor sits on the caret).
func (e *editor) selRange() (lo, hi int, ok bool) {
	if !e.selOn {
		return 0, 0, false
	}
	a, c := clampInt(e.selAnchor, 0, e.total()), e.absCaret()
	if a == c {
		return 0, 0, false
	}
	if a > c {
		a, c = c, a
	}
	return a, c, true
}

// HasSelection reports whether any text is selected.
func (e *editor) HasSelection() bool {
	_, _, ok := e.selRange()
	return ok
}

// ClearSelection drops the selection and leaves the caret where it is.
func (e *editor) ClearSelection() { e.selOn = false }

// Extend runs a caret movement while keeping the selection anchored: the first
// call plants the anchor at the caret, later calls keep it, so shift+arrows
// grow and shrink the same span.
func (e *editor) Extend(move func()) {
	if !e.selOn {
		e.selAnchor, e.selOn = e.absCaret(), true
	}
	move()
}

// SelectAll selects the whole buffer and puts the caret at its end.
func (e *editor) SelectAll() {
	e.selAnchor, e.selOn = 0, true
	e.BufferEnd()
}

// Collapse ends a selection the way every textarea does when an arrow key is
// pressed: the caret jumps to the start of the span (Left) or its end (Right).
// It reports whether a selection existed, in which case the key is spent.
func (e *editor) Collapse(toEnd bool) bool {
	lo, hi, ok := e.selRange()
	e.selOn = false
	if !ok {
		return false
	}
	if toEnd {
		e.setRuneOffset(hi)
	} else {
		e.setRuneOffset(lo)
	}
	return true
}

// SelectedText is the selected span as plain text ("\n" between lines).
func (e *editor) SelectedText() string {
	lo, hi, ok := e.selRange()
	if !ok {
		return ""
	}
	r := []rune(e.Text())
	return string(r[lo:min(hi, len(r))])
}

// DeleteSelection removes the selected span and reports whether there was one.
// The selection state is cleared either way, so a stale anchor never survives
// an edit.
func (e *editor) DeleteSelection() bool {
	lo, hi, ok := e.selRange()
	e.selOn = false
	if !ok {
		return false
	}
	e.deleteRange(lo, hi)
	return true
}

// lineOffset is the absolute offset of the first rune of line row.
func (e *editor) lineOffset(row int) int {
	n := 0
	for i := 0; i < row && i < len(e.lines); i++ {
		n += len(e.lines[i]) + 1
	}
	return n
}

// BackslashNewline turns a "\" typed right before the caret into a line break.
// It is the fallback for terminals that cannot tell Shift/Ctrl/Cmd+Enter from
// plain Enter (Terminal.app, conhost, Windows Terminal for Shift+Enter): type
// "\" and press Enter. Reports whether it fired; a selection disables it.
func (e *editor) BackslashNewline() bool {
	if e.HasSelection() || e.col == 0 || e.lines[e.row][e.col-1] != '\\' {
		return false
	}
	e.pushUndo()
	r := e.lines[e.row]
	e.lines[e.row] = append(append([]rune{}, r[:e.col-1]...), r[e.col:]...)
	e.col--
	e.insertNoUndo("\n")
	return true
}
