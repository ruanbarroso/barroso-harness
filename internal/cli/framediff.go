package cli

import (
	"fmt"
	"strconv"
	"strings"
)

// Row diff of the full-screen frame.
//
// drawLocked builds a frame as a series of absolutely positioned rows
// ("\033[r;cH" + text + clear-to-end). Writing the whole frame every time is
// fine on a local terminal, but over SSH (or through tmux, or any terminal that
// ignores synchronized output, mode 2026) the terminal shows the half-painted
// frame between the erase of a row and its repaint, which reads as flicker.
// emitFrame keeps the text last written to each row and sends only the rows
// that changed. Whatever else paints rows behind its back (the spinner's
// footer repaint, the hover repaints) calls forgetRows so the next frame
// rewrites them.

// positioned reports the row of an absolute cursor position "\033[r;cH".
func positioned(seq string) (row int, ok bool) {
	if len(seq) < 6 || seq[0] != '\033' || seq[1] != '[' || seq[len(seq)-1] != 'H' {
		return 0, false
	}
	p := strings.SplitN(seq[2:len(seq)-1], ";", 2)
	if len(p) != 2 {
		return 0, false
	}
	r, err1 := strconv.Atoi(p[0])
	_, err2 := strconv.Atoi(p[1])
	if err1 != nil || err2 != nil || r <= 0 {
		return 0, false
	}
	return r, true
}

// forgetRows drops the remembered text of rows first..last, so the next frame
// repaints them even if the frame text is the same as before.
func (t *screen) forgetRows(first, last int) {
	for r := first; r <= last; r++ {
		delete(t.prevRows, r)
	}
}

// emitFrame writes a frame built by drawLocked / drawHomeLocked, sending only
// the rows whose text changed since the last frame. A frame it cannot split
// into rows (relative cursor movement, newlines) is written whole.
func (t *screen) emitFrame(frame string) {
	body := strings.TrimSuffix(frame, escSyncEnd)

	// The caret placement closing the frame ("\033[r;cH" + show cursor)
	// always goes out.
	tail := ""
	if strings.HasSuffix(body, escShowCursor) {
		cut := len(body) - len(escShowCursor)
		if k := strings.LastIndex(body[:cut], "\033["); k >= 0 && escapeEnd(body, k) == cut {
			if _, ok := positioned(body[k:cut]); ok {
				tail, body = body[k:], body[:k]
			}
		}
	}

	var (
		prefix  string // everything before the first row (sync start, hide cursor, clear, tab title)
		order   []int
		rows    = map[int]*strings.Builder{}
		cur     *strings.Builder
		started bool
	)
	for i := 0; i < len(body); {
		if body[i] != '\033' {
			j := i
			for j < len(body) && body[j] != '\033' {
				j++
			}
			if started {
				if strings.ContainsRune(body[i:j], '\n') {
					t.prevRows = nil
					fmt.Fprint(t.out, frame)
					return
				}
				cur.WriteString(body[i:j])
			} else {
				prefix += body[i:j]
			}
			i = j
			continue
		}
		j := escapeEnd(body, i)
		seq := body[i:j]
		if r, ok := positioned(seq); ok {
			started = true
			b, seen := rows[r]
			if !seen {
				b = &strings.Builder{}
				rows[r] = b
				order = append(order, r)
			}
			cur = b
			cur.WriteString(seq)
		} else if started {
			if last := seq[len(seq)-1]; seq[1] == '[' && strings.IndexByte("ABCDEFGJSTdf", last) >= 0 {
				// relative movement or screen erase inside a row
				t.prevRows = nil
				fmt.Fprint(t.out, frame)
				return
			}
			cur.WriteString(seq)
		} else {
			prefix += seq
		}
		i = j
	}
	if !started {
		t.prevRows = nil
		fmt.Fprint(t.out, frame)
		return
	}

	full := t.prevRows == nil || strings.Contains(prefix, escClear)
	if !full {
		for r := range t.prevRows {
			if _, ok := rows[r]; !ok {
				full = true // a row painted before and not now would keep stale text
				break
			}
		}
	}

	var out strings.Builder
	out.WriteString(prefix)
	next := make(map[int]string, len(rows))
	for _, r := range order {
		txt := rows[r].String()
		next[r] = txt
		if full || t.prevRows[r] != txt {
			out.WriteString(txt)
		}
	}
	t.prevRows = next
	out.WriteString(tail)
	out.WriteString(escSyncEnd)
	fmt.Fprint(t.out, out.String())
}
