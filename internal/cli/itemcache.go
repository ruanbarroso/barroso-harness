// Row cache for transcript items. Rendering an item (markdown-free but still
// JSON decoding, wrapping and padding) is the bulk of a frame on a long
// conversation, and almost none of the items change between two frames.
package cli

import "time"

// itemSig is every input of an item's rendering. Two equal signatures render
// the same rows, so the cached rows are reused. Strings compare by pointer
// first, so an unchanged field costs nothing even when it is large.
type itemSig struct {
	width                          int
	hover                          bool
	open, pending, running, failed bool
	spin                           int
	text, title, name, args, out   string
	live, state, taskID            string
	images                         int
	dur                            time.Duration
	members                        int
	memberHash                     uint64
}

// itemRows is one cached rendering: the rows as wrapped() emits them, plus the
// clickable answer that the painter asks for once per visible row.
type itemRows struct {
	sig        itemSig
	rows       []string
	click      bool
	clickKnown bool
}

func (t *screen) sigOf(it *item, width int, hover bool) itemSig {
	s := itemSig{
		width: width, hover: hover,
		open: it.open, pending: it.pending, running: it.running, failed: it.failed,
		text: it.text, title: it.title, name: it.name, args: it.args, out: it.out,
		live: it.live, state: it.state, taskID: it.taskID,
		images: len(it.images), dur: it.dur, members: len(it.members),
	}
	spinning := it.running
	var h uint64 = 1469598103934665603
	mix := func(v uint64) { h = (h ^ v) * 1099511628211 }
	for _, m := range it.members {
		b := uint64(len(m.out))<<8 | uint64(len(m.args))<<24
		if m.open {
			b |= 1
		}
		if m.failed {
			b |= 2
		}
		if m.running {
			b |= 4
			spinning = true
		}
		mix(b)
		for i := 0; i < len(m.name); i++ {
			mix(uint64(m.name[i]))
		}
	}
	s.memberHash = h
	if spinning { // the glyph only matters while something runs
		s.spin = t.spinnerSeqVal / 2
	}
	return s
}

// itemEntry returns the item's rows for this width, rendering only when its
// signature changed since the last frame.
func (t *screen) itemEntry(it *item, width int) *itemRows {
	box := it.kind == "user" || it.kind == "shell" || it.kind == "block"
	w := width
	if box {
		// Boxes span the pane from the bar's column; they are sized to it and
		// never re-wrapped.
		w = t.conversationWidth()
	}
	hover := it.id == t.hoverItem && t.clickable(it)
	sig := t.sigOf(it, w, hover)
	if e := t.itemRows[it.id]; e != nil && e.sig == sig {
		return e
	}
	e := &itemRows{sig: sig}
	rows := t.renderItem(it, w, hover, false)
	if !box {
		for i, r := range rows {
			rows[i] = "  " + r
		}
	}
	e.rows = rows
	t.itemRows[it.id] = e
	return e
}
