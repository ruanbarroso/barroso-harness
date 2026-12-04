package cli

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// bigScreen builds a long conversation like a multi-hour session: user boxes,
// thoughts, tool calls with output, shell blocks and markdown answers.
func bigScreen(tb testing.TB, turns int) *screen {
	tb.Helper()
	before := screenSize
	screenSize = func() (int, int) { return 160, 50 }
	tb.Cleanup(func() { screenSize = before })
	colorsOn = true
	tb.Cleanup(func() { colorsOn = false })
	sc := &screen{out: io.Discard}
	sc.Estado(panelState{model: "m", cwd: "~/proj"})
	// Built without appendLocked: that path repaints per call, which is the cost
	// under test, and would make the fixture itself take minutes.
	sc.items = map[int]*item{}
	addItem := func(it *item) {
		sc.nextItem++
		it.id = sc.nextItem
		sc.items[it.id] = it
		sc.lines = append(sc.lines, "", itemMark+fmt.Sprint(it.id))
	}
	for i := 0; i < turns; i++ {
		addItem(&item{kind: "user", text: fmt.Sprintf("pergunta %d: %s", i, strings.Repeat("texto longo da pergunta ", 8))})
		title, body := reasoningSummary(fmt.Sprintf("**Titulo %d**\n%s", i, strings.Repeat("raciocinio sobre o problema\n", 6)))
		addItem(&item{kind: "thought", title: title, text: strings.TrimRight(body, "\n"), dur: 2 * time.Second})
		addItem(&item{kind: "tool", name: "shell", args: `{"command":"ls -la"}`, out: cleanOutput(strings.Repeat("arquivo-qualquer.go  12345 bytes\n", 30))})
		addItem(&item{kind: "tool", name: "read", args: `{"path":"/tmp/x.go"}`, out: cleanOutput(strings.Repeat("func x() { return }\n", 40))})
		sc.lines = append(sc.lines, "")
		sc.lines = append(sc.lines, strings.Split(renderMarkdown(strings.Repeat("Resposta com **negrito** e `codigo` e um texto razoavelmente longo para quebrar linha. ", 6)+"\n\n- item um\n- item dois\n\n```go\nfunc main() {}\n```\n", 100), "\n")...)
	}
	sc.trim()
	return sc
}

func TestPerfReport(t *testing.T) {
	sc := bigScreen(t, 400)
	sc.mu.Lock()
	n := len(sc.lines)
	rows := sc.wrappedRows()
	sc.mu.Unlock()
	t.Logf("lines=%d wrappedRows=%d", n, rows)
	measure := func(name string, f func()) {
		start := time.Now()
		const N = 20
		for i := 0; i < N; i++ {
			f()
		}
		t.Logf("%-18s %v/op", name, time.Since(start)/N)
	}
	measure("wrapped", func() { sc.mu.Lock(); sc.wrapped(sc.conversationWidth() - 2); sc.mu.Unlock() })
	measure("drawLocked", func() { sc.mu.Lock(); sc.drawLocked(); sc.mu.Unlock() })
	measure("scrollUp", func() { sc.mu.Lock(); sc.scrollUp(3); sc.mu.Unlock() })
	measure("Adicionar", func() { sc.Adicionar("linha nova") })
}

func BenchmarkDrawBig(b *testing.B) {
	sc := bigScreen(b, 400)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sc.mu.Lock()
		sc.drawLocked()
		sc.mu.Unlock()
	}
}

func BenchmarkWrappedBig(b *testing.B) {
	sc := bigScreen(b, 400)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sc.mu.Lock()
		sc.wrapped(sc.conversationWidth() - 2)
		sc.mu.Unlock()
	}
}

// TestInputStormStaysResponsive replays what froze the CLI: a burst of wheel
// ticks, pointer moves and typing against a 5000-line conversation. Merged
// the way the key loop does, the whole burst must cost a few frames, not one
// frame per event.
func TestInputStormStaysResponsive(t *testing.T) {
	sc := bigScreen(t, 400)
	in := make(chan keyEvent, 1024)
	out := make(chan keyEvent)
	go coalesceKeys(in, out)
	for i := 0; i < 300; i++ {
		in <- keyEvent{mouse: true, action: "rodacima", row: 10, col: 20}
		in <- keyEvent{mouse: true, action: "mousemove", row: 10 + i%5, col: 21}
	}
	for _, r := range "olá, tudo bem?" {
		in <- keyEvent{text: string(r)}
	}
	for i := 0; i < 100; i++ {
		in <- keyEvent{mouse: true, action: "rodabaixo", row: 10, col: 20}
	}
	close(in)
	start := time.Now()
	var events, ticks int
	var typed strings.Builder
	for k := range out {
		events++
		switch k.action {
		case "rodacima":
			ticks += k.ticks()
			sc.mu.Lock()
			sc.wheelScrollN(k.row, k.col, 1, k.ticks())
			sc.mu.Unlock()
		case "rodabaixo":
			ticks -= k.ticks()
			sc.mu.Lock()
			sc.wheelScrollN(k.row, k.col, -1, k.ticks())
			sc.mu.Unlock()
		case "mousemove":
			sc.mu.Lock()
			sc.mouseHover(k.row, k.col)
			sc.mu.Unlock()
		default:
			typed.WriteString(k.text)
			sc.mu.Lock()
			sc.drawLocked()
			sc.mu.Unlock()
		}
	}
	if typed.String() != "olá, tudo bem?" {
		t.Fatalf("typing was altered: %q", typed.String())
	}
	if ticks != 200 {
		t.Fatalf("wheel ticks lost: net %d, want 200", ticks)
	}
	t.Logf("%d events after merging, %v", events, time.Since(start))
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("burst took %v", d)
	}
}

func TestCoalesceKeepsOrderAndClicks(t *testing.T) {
	in := make(chan keyEvent, 16)
	out := make(chan keyEvent)
	go coalesceKeys(in, out)
	in <- keyEvent{mouse: true, action: "rodacima", row: 1, col: 1}
	in <- keyEvent{text: "a"}
	in <- keyEvent{mouse: true, action: "rodacima", row: 1, col: 1}
	in <- keyEvent{mouse: true, action: "mousedown", row: 2, col: 2}
	in <- keyEvent{mouse: true, action: "mousedown", row: 2, col: 2}
	close(in)
	var got []string
	for k := range out {
		got = append(got, k.action+k.text)
	}
	if want := "rodacima a rodacima mousedown mousedown"; strings.Join(got, " ") != want {
		t.Fatalf("got %v", got)
	}
}
