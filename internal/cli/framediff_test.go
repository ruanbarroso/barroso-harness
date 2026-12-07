package cli

import (
	"strings"
	"testing"
)

// An unchanged frame must not rewrite the rows (the SSH flicker).
// line grew. Reports how many bytes and how many rows each frame rewrites.
func TestUnchangedFrameRewritesNothing(t *testing.T) {
	sc, sb := newTestScreen(t, 160, 40, panelState{model: "m", cwd: "~/proj"})
	for i := 0; i < 30; i++ {
		sc.Adicionar("linha de conversa numero " + itoa(i))
	}
	sc.mu.Lock()
	sc.busy = true
	sc.drawLocked()
	sb.Reset()
	sc.drawLocked() // nothing changed at all
	same := sb.Len()
	rows := strings.Count(sb.String(), "\033[K")
	sb.Reset()
	sc.mu.Unlock()
	t.Logf("identical frame: %d bytes, %d row clears+rewrites", same, rows)
	if rows > 3 {
		t.Fatalf("an unchanged frame rewrote %d rows (%d bytes)", rows, same)
	}
}

// Only the row that changed goes out, and replaying the diffs on top of the
// first frame gives the same screen as a full repaint.
func TestFrameDiffSendsOnlyChangedRows(t *testing.T) {
	sc, sb := newTestScreen(t, 160, 40, panelState{model: "m", cwd: "~/proj"})
	for i := 0; i < 30; i++ {
		sc.Adicionar("linha de conversa numero " + itoa(i))
	}
	sc.mu.Lock()
	sc.drawLocked()
	first := sb.String()
	sb.Reset()
	sc.mu.Unlock()
	sc.Adicionar("a nova linha")
	diff := sb.String()
	if strings.Contains(diff, escClear) {
		t.Fatal("an incremental frame must not clear the screen")
	}
	if full := strings.Count(first, "\033[K"); strings.Count(diff, "\033[K") >= full/2 {
		t.Fatalf("diff rewrote %d rows of %d", strings.Count(diff, "\033[K"), full)
	}
	got := visualize(first+diff, 160, 40)
	want := visualize(sc.frame(), 160, 40)
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d differs after replaying the diff:\n got %q\nwant %q", i+1, got[i], want[i])
		}
	}
}
