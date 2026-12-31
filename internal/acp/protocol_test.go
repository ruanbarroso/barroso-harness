package acp

// JSON-RPC level tests of the self-started turn, cancel and queue sequences,
// with the real runtime.Session against a fake local provider.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/runtime"
)

// scripted is a fake chat-completions provider: it answers "ok", holds the
// requests whose last user message has the hold marker until released, and
// fails the next `fail` requests with a non-retryable status.
type scripted struct {
	srv     *httptest.Server
	hold    atomic.Value // string
	release chan struct{}
	held    chan struct{}
	fail    atomic.Int32

	mu   sync.Mutex
	reqs [][]map[string]any
}

func newScripted(t *testing.T) *scripted {
	p := &scripted{release: make(chan struct{}), held: make(chan struct{}, 16)}
	p.hold.Store("")
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		last := ""
		for _, m := range req.Messages {
			if m["role"] == "user" {
				last, _ = m["content"].(string)
			}
		}
		p.mu.Lock()
		p.reqs = append(p.reqs, req.Messages)
		p.mu.Unlock()
		if p.fail.Load() > 0 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"nope"}}`))
			return
		}
		if h := p.hold.Load().(string); h != "" && strings.Contains(last, h) {
			p.held <- struct{}{}
			select {
			case <-p.release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		b, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": "answer"}, "finish_reason": "stop"}}})
		_, _ = w.Write([]byte("data: " + string(b) + "\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *scripted) requests() [][]map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]map[string]any(nil), p.reqs...)
}

// count is how many user messages of the request contain s.
func count(req []map[string]any, s string) (n int) {
	for _, m := range req {
		if c, _ := m["content"].(string); m["role"] == "user" && strings.Contains(c, s) {
			n++
		}
	}
	return n
}

func (p *scripted) waitHeld(t *testing.T) {
	t.Helper()
	select {
	case <-p.held:
	case <-time.After(5 * time.Second):
		t.Fatal("the provider never got the held request")
	}
}

func realSession(t *testing.T, p *scripted) (*harness, string) {
	t.Helper()
	t.Setenv("BARROSO_HARNESS_HOME", t.TempDir())
	cfg := config.Config{
		CurrentProvider: "test",
		Providers:       map[string]*config.Provider{"test": {BaseURL: p.srv.URL, APIKey: "k", Protocol: config.ProtocoloChatCompletions}},
		Model:           "fake", Janela: 100_000,
	}
	a := Novo(cfg)
	a.HabilitarAvisosSubagentes()
	out := &pipe{}
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = a.Handle(ctx, pr, out) }()
	h := &harness{a: a, out: out, input: pw, cancel: cancel}
	h.send(t, MetSessionNovo, "new", map[string]any{"cwd": t.TempDir()})
	ls := waitLines(t, h.out, 1)
	return h, ls[0].Result["sessionId"].(string)
}

func metaOf(l line, key string) (map[string]any, bool) {
	var m map[string]map[string]any
	if len(l.Params.Update.Meta) == 0 || json.Unmarshal(l.Params.Update.Meta, &m) != nil {
		return nil, false
	}
	v, ok := m[key]
	return v, ok
}

func hasMeta(key string) func(line) bool {
	return func(l line) bool { _, ok := metaOf(l, key); return ok }
}

func turnEndState(state string) func(line) bool {
	return func(l line) bool { m, ok := metaOf(l, TurnEndMeta); return ok && m["state"] == state }
}

func isKind(kind string) func(line) bool {
	return func(l line) bool { return l.Params.Update.SessionUpdate == kind }
}

func (h *harness) wait(t *testing.T, f func(line) bool) []line {
	t.Helper()
	waitFor(t, func() bool { return find(readLines(t, h.out), f) >= 0 })
	return readLines(t, h.out)
}

func (h *harness) notifyCancel(t *testing.T, id string, meta map[string]any) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": MetCancel, "params": map[string]any{"sessionId": id, "_meta": meta}})
	if _, err := h.input.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
}

const subNotice = "[subagents] Sub-agents finished: t1"

func TestSelfTurnOpensWithTurnStartAndClosesWithTurnEnd(t *testing.T) {
	p := newScripted(t)
	h, id := realSession(t, p)
	before := len(readLines(t, h.out))
	h.a.AvisarSubagentes(id, onceFetch(subNotice))
	ls := h.wait(t, turnEndState("completed"))[before:]
	start, ok := metaOf(ls[0], TurnStartMeta)
	if !ok || start["source"] != "notice" || ls[0].Params.Update.SessionUpdate != "session_info_update" {
		t.Fatalf("first update of a self turn must be turnStart:\n%s", h.out.String())
	}
	if ls[1].Params.Update.SessionUpdate != "user_message_chunk" || find(ls, isKind("agent_message_chunk")) < 0 {
		t.Fatalf("unexpected self turn:\n%s", h.out.String())
	}
}

func TestInitializeAdvertisesTurnStart(t *testing.T) {
	h := setup(t, newFakeTurn())
	h.send(t, MetInitialize, 1, map[string]any{"protocolVersion": 99})
	r := waitLines(t, h.out, 1)[0]
	meta := r.Result["agentCapabilities"].(map[string]any)["_meta"].(map[string]any)
	if meta[TurnStartMeta] != true || r.Result["protocolVersion"] != float64(1) {
		t.Fatalf("initialize = %v", r.Result)
	}
}

// Stop on a prompt queued behind a self turn: it must not run afterwards.
func TestCancelDuringSelfTurnCancelsQueuedPrompts(t *testing.T) {
	for name, meta := range map[string]map[string]any{"plain": nil, "clearQueue": {ClearQueueMeta: true}} {
		for _, asNotification := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				p := newScripted(t)
				p.hold.Store("[subagents]")
				h, id := realSession(t, p)
				h.a.AvisarSubagentes(id, onceFetch(subNotice))
				p.waitHeld(t)
				h.prompt(t, 10, id, "SECOND")
				h.prompt(t, 11, id, "THIRD")
				h.wait(t, queueState("queued", "11"))
				if asNotification {
					h.notifyCancel(t, id, meta)
				} else {
					h.send(t, MetCancel, 20, map[string]any{"sessionId": id, "_meta": meta})
				}
				h.wait(t, isResponse("10"))
				ls := h.wait(t, isResponse("11"))
				end := find(ls, turnEndState("cancelled"))
				for _, rid := range []string{"10", "11"} {
					i := find(ls, isResponse(rid))
					if stopReasonOf(ls[i]) != "cancelled" || end < 0 || i < end {
						t.Fatalf("prompt %s must be answered cancelled after turnEnd:\n%s", rid, h.out.String())
					}
				}
				if asNotification && find(ls, isResponse("20")) >= 0 {
					t.Fatal("a notification must not be answered")
				}
				// The session is free and the cancelled prompts never reached the model.
				h.prompt(t, 12, id, "FOURTH")
				h.wait(t, isResponse("12"))
				reqs := p.requests()
				last := reqs[len(reqs)-1]
				if count(last, "SECOND")+count(last, "THIRD") != 0 || count(last, "FOURTH") != 1 {
					t.Fatalf("cancelled prompts reached the model: %v", last)
				}
			})
		}
	}
}

func TestCancelNotificationStopsClientTurnAndKeepsQueue(t *testing.T) {
	p := newScripted(t)
	p.hold.Store("FIRST")
	h, id := realSession(t, p)
	h.prompt(t, 10, id, "FIRST")
	p.waitHeld(t)
	h.prompt(t, 11, id, "SECOND")
	h.wait(t, queueState("queued", "11"))
	p.hold.Store("")
	h.notifyCancel(t, id, nil)
	ls := h.wait(t, isResponse("11"))
	if stopReasonOf(ls[find(ls, isResponse("10"))]) != "cancelled" || stopReasonOf(ls[find(ls, isResponse("11"))]) != "end_turn" {
		t.Fatalf("unexpected responses:\n%s", h.out.String())
	}
}

func TestCancelNotificationForUnknownSessionIsSilent(t *testing.T) {
	h := setup(t, newFakeTurn())
	h.notifyCancel(t, "nope", nil)
	h.send(t, MetInitialize, 1, nil)
	if ls := waitLines(t, h.out, 1); len(ls) != 1 || string(ls[0].ID) != "1" {
		t.Fatalf("notification was answered:\n%s", h.out.String())
	}
}

func TestModelChangeDuringSelfTurnAppliesAfterIt(t *testing.T) {
	p := newScripted(t)
	p.hold.Store("[subagents]")
	h, id := realSession(t, p)
	s, _ := h.a.lookupSession(id)
	sess := s.turn.(*runtime.Session)
	h.a.AvisarSubagentes(id, onceFetch(subNotice))
	p.waitHeld(t)
	h.send(t, MetSetConfig, 5, map[string]any{"sessionId": id, "configId": "effort", "value": "high"})
	ls := h.wait(t, isResponse("5"))
	r := ls[find(ls, isResponse("5"))]
	b, _ := json.Marshal(r.Result)
	if r.Error != nil || !strings.Contains(string(b), `"currentValue":"high"`) {
		t.Fatalf("change should be accepted and reported: %+v", r)
	}
	if got := sess.Config().Effort; got == "high" {
		t.Fatal("the running turn's config was changed")
	}
	h.prompt(t, 10, id, "next")
	close(p.release)
	h.wait(t, isResponse("10"))
	if got := sess.Config().Effort; got != "high" {
		t.Fatalf("deferred change not applied: %q", got)
	}
}

func TestFailedNoticeRetryDoesNotRepeatTheMessage(t *testing.T) {
	old := noticeBackoff
	noticeBackoff = func(int) time.Duration { return 200 * time.Millisecond }
	t.Cleanup(func() { noticeBackoff = old })
	p := newScripted(t)
	p.fail.Store(1)
	h, id := realSession(t, p)
	h.a.AvisarSubagentes(id, onceFetch(subNotice))
	waitFor(t, func() bool {
		n := 0
		for _, l := range readLines(t, h.out) {
			if turnEndState("failed")(l) {
				n++
			}
		}
		return n == 2
	})
	p.fail.Store(0)
	ls := h.wait(t, turnEndState("completed"))
	chunks, starts, failed := 0, 0, 0
	for _, l := range ls {
		if isKind("user_message_chunk")(l) {
			chunks++
		}
		if hasMeta(TurnStartMeta)(l) {
			starts++
		}
		if turnEndState("failed")(l) {
			failed++
		}
	}
	if chunks != 1 || starts != 3 || failed != 2 {
		t.Fatalf("chunks=%d starts=%d failed=%d:\n%s", chunks, starts, failed, h.out.String())
	}
	reqs := p.requests()
	if n := count(reqs[len(reqs)-1], subNotice); n != 1 {
		t.Fatalf("the notice is %d times in the history", n)
	}
}

// keeperTurn fails without recording, like a turn blocked by a prompt hook,
// or panics.
type keeperTurn struct {
	panics bool
	kept   chan string
	calls  atomic.Int32
}

func (k *keeperTurn) Send(context.Context, runtime.Renderer, string, string) error {
	if k.calls.Add(1); k.panics {
		panic("boom")
	}
	return io.ErrUnexpectedEOF
}
func (k *keeperTurn) KeepPrompt(s string) { k.kept <- s }

func TestBlockedNoticeIsKeptWhenItGivesUp(t *testing.T) {
	old := noticeBackoff
	noticeBackoff = func(int) time.Duration { return time.Millisecond }
	t.Cleanup(func() { noticeBackoff = old })
	k := &keeperTurn{kept: make(chan string, 4)}
	h, id := newQueueSession(t, k)
	h.a.AvisarSubagentes(id, onceFetch(subNotice))
	select {
	case got := <-k.kept:
		if got != subNotice || k.calls.Load() != maxNoticeRetries+1 {
			t.Fatalf("kept %q after %d attempts", got, k.calls.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the notice was lost")
	}
}

func TestPanicsEndTheTurnProperly(t *testing.T) {
	old := noticeBackoff
	noticeBackoff = func(int) time.Duration { return time.Hour }
	t.Cleanup(func() { noticeBackoff = old })
	k := &keeperTurn{panics: true, kept: make(chan string, 4)}
	h, id := newQueueSession(t, k)
	h.a.AvisarSubagentes(id, onceFetch(subNotice))
	h.wait(t, turnEndState("failed"))
	for _, rid := range []string{"10", "11"} {
		h.prompt(t, json.Number(rid), id, "x")
		ls := h.wait(t, isResponse(rid))
		if e := ls[find(ls, isResponse(rid))].Error; e == nil || e.Code != CodErroAgente {
			t.Fatalf("panic in a client turn = %+v", e)
		}
	}
}

// SIGTERM path: the self turn gets its turnEnd, the prompt stays unanswered.
func TestShutdownEndsSelfTurnAndLeavesPromptsUnanswered(t *testing.T) {
	for _, self := range []bool{true, false} {
		p := newScripted(t)
		p.hold.Store("HOLD")
		h, id := realSession(t, p)
		if self {
			h.a.AvisarSubagentes(id, onceFetch(subNotice+" HOLD"))
			p.waitHeld(t)
			h.prompt(t, 10, id, "queued")
			h.wait(t, queueState("queued", "10"))
		} else {
			h.prompt(t, 10, id, "HOLD")
			p.waitHeld(t)
		}
		h.a.Desligar(5 * time.Second)
		ls := readLines(t, h.out)
		if self && find(ls, turnEndState("cancelled")) < 0 {
			t.Fatalf("no turnEnd:\n%s", h.out.String())
		}
		if find(ls, isResponse("10")) >= 0 {
			t.Fatalf("prompt answered during shutdown:\n%s", h.out.String())
		}
		var fetched atomic.Bool
		h.a.AvisarSubagentes(id, func() (string, bool) { fetched.Store(true); return "late", true })
		time.Sleep(50 * time.Millisecond)
		if fetched.Load() {
			t.Fatal("a notice was consumed during shutdown")
		}
	}
}

func TestJoinPromptKeepsResourceLinks(t *testing.T) {
	var blocks []promptBlock
	raw := `[{"type":"text","text":"a"},{"type":"text","text":"b"},{"type":"resource_link","uri":"file:///x","name":"x"},
		{"type":"resource","resource":{"uri":"file:///y","text":"body"}},{"type":"image","data":"AA"},{"type":"text","text":"c"}]`
	if err := json.Unmarshal([]byte(raw), &blocks); err != nil {
		t.Fatal(err)
	}
	text, ignored := joinPrompt(blocks)
	if want := "ab\n[x](file:///x)\nResource file:///y:\nbody\nc"; text != want || ignored != 1 {
		t.Fatalf("text=%q ignored=%d", text, ignored)
	}
}

func TestSessionSetupReachesTheHost(t *testing.T) {
	got := make(chan SessionSetup, 2)
	a := Novo(config.Config{})
	a.NewSessionWith = func(_ config.Config, s SessionSetup) (Turno, string) { got <- s; return newFakeTurn(), "s-1" }
	a.LoadSessionWith = func(_ config.Config, _ string, s SessionSetup) (Turno, error) { got <- s; return newFakeTurn(), nil }
	out := &pipe{}
	pr, pw := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = a.Handle(ctx, pr, out) }()
	h := &harness{a: a, out: out, input: pw, cancel: cancel}
	servers := []any{map[string]any{"name": "m", "command": "c", "args": []string{"-x"}, "env": []any{map[string]any{"name": "K", "value": "V"}}}}
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": "/w1", "mcpServers": servers})
	h.send(t, MetResume, 2, map[string]any{"sessionId": "old", "cwd": "/w2", "mcpServers": servers})
	waitLines(t, h.out, 2)
	for _, cwd := range []string{"/w1", "/w2"} {
		s := <-got
		if s.CWD != cwd || len(s.MCPServers) != 1 || s.MCPServers[0].Env[0].Value != "V" || s.MCPServers[0].Args[0] != "-x" {
			t.Fatalf("setup = %+v", s)
		}
	}
}
