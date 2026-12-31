package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/runtime"
)

// gateTurn runs one prompt at a time and holds each turn until the test
// releases it (or the ctx dies). It fails the test if two turns overlap.
type gateTurn struct {
	t       *testing.T
	release chan struct{}
	started chan string // prompt text of each turn that starts

	mu      sync.Mutex
	prompts []string
	active  atomic.Int32
}

func newGateTurn(t *testing.T) *gateTurn {
	return &gateTurn{t: t, release: make(chan struct{}), started: make(chan string, 256)}
}

func (g *gateTurn) Send(ctx context.Context, rend runtime.Renderer, _, prompt string) error {
	if g.active.Add(1) != 1 {
		g.t.Errorf("two turns of the same session overlapped (prompt %q)", prompt)
	}
	defer g.active.Add(-1)
	g.mu.Lock()
	g.prompts = append(g.prompts, prompt)
	g.mu.Unlock()
	g.started <- prompt
	select {
	case <-g.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	rend.Resposta("done " + prompt)
	return nil
}

func (g *gateTurn) got() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.prompts...)
}

// waitStarted waits for the turn of the given prompt to start.
func (g *gateTurn) waitStarted(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-g.started:
		if got != want {
			t.Fatalf("turn started with %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("turn %q did not start", want)
	}
}

func (g *gateTurn) noStart(t *testing.T) {
	t.Helper()
	select {
	case got := <-g.started:
		t.Fatalf("turn %q started when it should not have", got)
	case <-time.After(60 * time.Millisecond):
	}
}

func (g *gateTurn) finish(t *testing.T) {
	t.Helper()
	select {
	case g.release <- struct{}{}:
	case <-time.After(5 * time.Second):
		t.Fatal("no turn waiting to be released")
	}
}

func newQueueSession(t *testing.T, g Turno) (*harness, string) {
	t.Helper()
	h := setup(t, g)
	h.send(t, MetSessionNovo, "new", map[string]any{"cwd": t.TempDir()})
	ls := waitLines(t, h.out, 1)
	return h, ls[0].Result["sessionId"].(string)
}

func (h *harness) prompt(t *testing.T, id any, session, text string) {
	t.Helper()
	h.send(t, MetPrompt, id, map[string]any{
		"sessionId": session,
		"prompt":    []map[string]string{{"type": "text", "text": text}},
	})
}

// find returns the index of the first line that satisfies f, or -1.
func find(ls []line, f func(line) bool) int {
	for i, l := range ls {
		if f(l) {
			return i
		}
	}
	return -1
}

func isResponse(id string) func(line) bool {
	return func(l line) bool { return string(l.ID) == id && (l.Result != nil || l.Error != nil) }
}

// queueState matches the session_info_update that reports the queue.
func queueState(state, id string) func(line) bool {
	return func(l line) bool {
		if l.Params.Update.SessionUpdate != "session_info_update" || len(l.Params.Update.Meta) == 0 {
			return false
		}
		var m map[string]struct {
			State     string          `json:"state"`
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(l.Params.Update.Meta, &m) != nil {
			return false
		}
		q, ok := m[PromptQueueCap]
		return ok && q.State == state && string(q.RequestID) == id
	}
}

func queueInfo(t *testing.T, l line) (position, depth int) {
	t.Helper()
	var m map[string]struct {
		Position int `json:"position"`
		Depth    int `json:"depth"`
	}
	if err := json.Unmarshal(l.Params.Update.Meta, &m); err != nil {
		t.Fatal(err)
	}
	return m[PromptQueueCap].Position, m[PromptQueueCap].Depth
}

func TestInitializeAdvertisesPromptQueue(t *testing.T) {
	h := setup(t, newFakeTurn())
	h.send(t, MetInitialize, 1, map[string]any{"protocolVersion": 1})
	waitLines(t, h.out, 1)
	if !strings.Contains(h.out.String(), `"`+PromptQueueCap+`":true`) {
		t.Fatalf("promptQueue capability missing: %s", h.out.String())
	}
}

// A prompt that arrives during a turn is queued (no -32001), announced, and its
// response only arrives after it ran. FIFO order, one turn at a time.
func TestPromptDuringTurnIsQueuedFIFO(t *testing.T) {
	g := newGateTurn(t)
	h, id := newQueueSession(t, g)

	h.prompt(t, 10, id, "um")
	g.waitStarted(t, "um")
	h.prompt(t, 11, id, "dois")
	h.prompt(t, 12, id, "tres")
	waitLines(t, h.out, 3) // new + two queued notices
	ls := readLines(t, h.out)
	i11 := find(ls, queueState("queued", "11"))
	i12 := find(ls, queueState("queued", "12"))
	if i11 < 0 || i12 < 0 || i11 > i12 {
		t.Fatalf("queued notices missing or out of order:\n%s", h.out.String())
	}
	if pos, depth := queueInfo(t, ls[i11]); pos != 1 || depth != 1 {
		t.Fatalf("first queued position/depth = %d/%d, want 1/1", pos, depth)
	}
	if pos, depth := queueInfo(t, ls[i12]); pos != 2 || depth != 2 {
		t.Fatalf("second queued position/depth = %d/%d, want 2/2", pos, depth)
	}
	if find(ls, isResponse("11")) >= 0 || find(ls, isResponse("12")) >= 0 {
		t.Fatalf("a queued prompt answered before running:\n%s", h.out.String())
	}
	g.noStart(t)

	g.finish(t)
	g.waitStarted(t, "dois")
	g.finish(t)
	g.waitStarted(t, "tres")
	g.finish(t)
	ls = waitLines(t, h.out, 1)
	waitFor(t, func() bool { return find(readLines(t, h.out), isResponse("12")) >= 0 })
	ls = readLines(t, h.out)

	for _, id := range []string{"10", "11", "12"} {
		i := find(ls, isResponse(id))
		if i < 0 || ls[i].Error != nil {
			t.Fatalf("prompt %s without a successful response:\n%s", id, h.out.String())
		}
	}
	r10, r11, r12 := find(ls, isResponse("10")), find(ls, isResponse("11")), find(ls, isResponse("12"))
	s11, s12 := find(ls, queueState("started", "11")), find(ls, queueState("started", "12"))
	if !(r10 < s11 && s11 < r11 && r11 < s12 && s12 < r12) {
		t.Fatalf("responses/starts out of order (r10=%d s11=%d r11=%d s12=%d r12=%d):\n%s", r10, s11, r11, s12, r12, h.out.String())
	}
	if got := g.got(); strings.Join(got, ",") != "um,dois,tres" {
		t.Fatalf("turn order = %q", got)
	}
}

// session/cancel stops the running turn only: the queue survives and the next
// prompt runs.
func TestCancelKeepsQueue(t *testing.T) {
	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	h.prompt(t, 10, id, "um")
	g.waitStarted(t, "um")
	h.prompt(t, 11, id, "dois")
	waitLines(t, h.out, 2)

	h.send(t, MetCancel, 20, map[string]any{"sessionId": id})
	g.waitStarted(t, "dois")
	g.finish(t)
	waitFor(t, func() bool { return find(readLines(t, h.out), isResponse("11")) >= 0 })

	ls := readLines(t, h.out)
	if r := ls[find(ls, isResponse("10"))]; r.Error != nil || stopReasonOf(r) != "cancelled" {
		t.Fatalf("cancelled turn should answer stopReason cancelled, got %+v", r)
	}
	if ls[find(ls, isResponse("11"))].Error != nil {
		t.Fatalf("queued prompt should have run after the cancel:\n%s", h.out.String())
	}
}

// With _meta.barroso/clearQueue the cancel also drops the queue; each dropped
// prompt is answered as cancelled.
func TestCancelWithClearQueueDropsQueue(t *testing.T) {
	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	h.prompt(t, 10, id, "um")
	g.waitStarted(t, "um")
	h.prompt(t, 11, id, "dois")
	h.prompt(t, 12, id, "tres")
	waitLines(t, h.out, 3)

	h.send(t, MetCancel, 20, map[string]any{"sessionId": id, "_meta": map[string]any{ClearQueueMeta: true}})
	waitFor(t, func() bool {
		ls := readLines(t, h.out)
		return find(ls, isResponse("10")) >= 0 && find(ls, isResponse("11")) >= 0 && find(ls, isResponse("12")) >= 0
	})
	g.noStart(t)
	ls := readLines(t, h.out)
	for _, id := range []string{"10", "11", "12"} {
		if r := ls[find(ls, isResponse(id))]; r.Error != nil || stopReasonOf(r) != "cancelled" {
			t.Fatalf("prompt %s should answer stopReason cancelled, got %+v", id, r)
		}
	}
	if got := g.got(); len(got) != 1 {
		t.Fatalf("only the first prompt should have run, got %q", got)
	}
	// The session is free again.
	h.prompt(t, 13, id, "quatro")
	g.waitStarted(t, "quatro")
	g.finish(t)
	waitFor(t, func() bool { return find(readLines(t, h.out), isResponse("13")) >= 0 })
}

// Closing the session cancels the turn, discards the queue (answering each
// prompt) and forgets the session.
func TestCloseSessionDiscardsQueue(t *testing.T) {
	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	h.prompt(t, 10, id, "um")
	g.waitStarted(t, "um")
	h.prompt(t, 11, id, "dois")
	h.prompt(t, 12, id, "tres")
	waitLines(t, h.out, 3)

	if !h.a.FecharSessao(id) {
		t.Fatal("FecharSessao should report the session existed")
	}
	if h.a.FecharSessao(id) {
		t.Fatal("closing twice should report false")
	}
	waitFor(t, func() bool {
		ls := readLines(t, h.out)
		return find(ls, isResponse("10")) >= 0 && find(ls, isResponse("11")) >= 0 && find(ls, isResponse("12")) >= 0
	})
	g.noStart(t)
	ls := readLines(t, h.out)
	for _, rid := range []string{"10", "11", "12"} {
		if r := ls[find(ls, isResponse(rid))]; r.Error != nil || stopReasonOf(r) != "cancelled" {
			t.Fatalf("prompt %s should answer stopReason cancelled, got %+v", rid, r)
		}
	}
	h.prompt(t, 13, id, "depois")
	waitFor(t, func() bool { return find(readLines(t, h.out), isResponse("13")) >= 0 })
	ls = readLines(t, h.out)
	if ls[find(ls, isResponse("13"))].Error == nil {
		t.Fatal("prompt to a closed session should fail")
	}
	done := make(chan struct{})
	go func() { h.a.Esperar(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Esperar did not return: a queued prompt leaked its running slot")
	}
}

// A failed turn does not stop the queue.
func TestFailedTurnStillRunsQueue(t *testing.T) {
	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	h.prompt(t, 10, id, "um")
	g.waitStarted(t, "um")
	h.prompt(t, 11, id, "dois")
	waitLines(t, h.out, 2)
	h.send(t, MetCancel, 20, map[string]any{"sessionId": id})
	g.waitStarted(t, "dois")
	g.finish(t)
	waitFor(t, func() bool { return find(readLines(t, h.out), isResponse("11")) >= 0 })
}

func TestPromptQueueFullReturns32001(t *testing.T) {
	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	h.prompt(t, 1000, id, "ativo")
	g.waitStarted(t, "ativo")
	for i := 0; i < maxQueuedPrompts; i++ {
		h.prompt(t, i, id, fmt.Sprintf("q%d", i))
	}
	waitLines(t, h.out, 1+maxQueuedPrompts)
	h.prompt(t, 2000, id, "excesso")
	waitFor(t, func() bool { return find(readLines(t, h.out), isResponse("2000")) >= 0 })
	ls := readLines(t, h.out)
	if e := ls[find(ls, isResponse("2000"))].Error; e == nil || e.Code != CodTurnoRodando {
		t.Fatalf("prompt over the limit should give -32001, got %+v", e)
	}
	h.send(t, MetCancel, 3000, map[string]any{"sessionId": id, "_meta": map[string]any{ClearQueueMeta: true}})
}

// Many clients hammering one session: every prompt runs exactly once, never two
// turns at the same time (gateTurn fails on overlap). Run with -race.
func TestConcurrentPromptsRunOnceEach(t *testing.T) {
	const n = 20
	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h.prompt(t, 100+i, id, fmt.Sprintf("p%d", i))
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		select {
		case <-g.started:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d turns started", i)
		}
		g.finish(t)
	}
	waitFor(t, func() bool {
		ls := readLines(t, h.out)
		for i := 0; i < n; i++ {
			if find(ls, isResponse(fmt.Sprint(100+i))) < 0 {
				return false
			}
		}
		return true
	})
	ls := readLines(t, h.out)
	for i := 0; i < n; i++ {
		if ls[find(ls, isResponse(fmt.Sprint(100+i)))].Error != nil {
			t.Fatalf("prompt %d failed:\n%s", 100+i, h.out.String())
		}
	}
	seen := map[string]int{}
	for _, p := range g.got() {
		seen[p]++
	}
	if len(seen) != n {
		t.Fatalf("expected %d distinct prompts, got %v", n, seen)
	}
	for p, c := range seen {
		if c != 1 {
			t.Fatalf("prompt %s ran %d times", p, c)
		}
	}
}

// Concurrent prompts, cancels and close must not race or leak running slots.
func TestQueueStressWithCancelAndClose(t *testing.T) {
	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			h.prompt(t, 100+i, id, fmt.Sprintf("p%d", i))
		}(i)
		go func(i int) {
			defer wg.Done()
			h.send(t, MetCancel, 500+i, map[string]any{"sessionId": id})
		}(i)
	}
	wg.Wait()
	time.Sleep(20 * time.Millisecond)
	h.a.FecharSessao(id)
	done := make(chan struct{})
	go func() { h.a.Esperar(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Esperar did not return after closing the session")
	}
}

// waitKeepalive matches the keepalive a queued prompt emits for itself.
func waitKeepalive(id string) func(line) bool {
	return func(l line) bool {
		if l.Params.Update.SessionUpdate != "session_info_update" || len(l.Params.Update.Meta) == 0 {
			return false
		}
		var m map[string]struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(l.Params.Update.Meta, &m) != nil {
			return false
		}
		k, ok := m["barroso/keepalive"]
		return ok && string(k.RequestID) == id
	}
}

func countLines(ls []line, f func(line) bool) int {
	n := 0
	for _, l := range ls {
		if f(l) {
			n++
		}
	}
	return n
}

// A prompt waiting in the queue keeps the wire speaking with its own
// keepalive (carrying its requestId), and stops once it starts.
func TestQueuedPromptKeepsAlive(t *testing.T) {
	old := keepaliveInterval
	keepaliveInterval = 5 * time.Millisecond
	t.Cleanup(func() { keepaliveInterval = old })

	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	h.prompt(t, 10, id, "um")
	g.waitStarted(t, "um")
	h.prompt(t, 11, id, "dois")
	waitFor(t, func() bool { return countLines(readLines(t, h.out), waitKeepalive("11")) >= 2 })

	g.finish(t)
	g.waitStarted(t, "dois")
	time.Sleep(30 * time.Millisecond) // let a late tick, if any, land
	n := countLines(readLines(t, h.out), waitKeepalive("11"))
	time.Sleep(60 * time.Millisecond)
	if after := countLines(readLines(t, h.out), waitKeepalive("11")); after != n {
		t.Fatalf("queued keepalive kept ticking after the prompt started (%d -> %d)", n, after)
	}
	g.finish(t)
	waitFor(t, func() bool { return find(readLines(t, h.out), isResponse("11")) >= 0 })
}

// A discarded queued prompt stops its keepalive too.
func TestDiscardedQueuedPromptStopsKeepalive(t *testing.T) {
	old := keepaliveInterval
	keepaliveInterval = 5 * time.Millisecond
	t.Cleanup(func() { keepaliveInterval = old })

	g := newGateTurn(t)
	h, id := newQueueSession(t, g)
	h.prompt(t, 10, id, "um")
	g.waitStarted(t, "um")
	h.prompt(t, 11, id, "dois")
	waitFor(t, func() bool { return countLines(readLines(t, h.out), waitKeepalive("11")) >= 1 })

	if !h.a.FecharSessao(id) {
		t.Fatal("session not found")
	}
	waitFor(t, func() bool { return find(readLines(t, h.out), isResponse("11")) >= 0 })
	time.Sleep(30 * time.Millisecond)
	n := countLines(readLines(t, h.out), waitKeepalive("11"))
	time.Sleep(60 * time.Millisecond)
	if after := countLines(readLines(t, h.out), waitKeepalive("11")); after != n {
		t.Fatalf("keepalive of a discarded prompt kept ticking (%d -> %d)", n, after)
	}
}
