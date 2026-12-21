package acp

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/runtime"
	"github.com/ruanbarroso/barroso-harness/internal/subagent"
)

// recTurn records every prompt it runs and answers with a fixed text; when
// gate is set, the first turn blocks until it is closed.
type recTurn struct {
	mu      sync.Mutex
	prompts []string
	gate    chan struct{}
	first   sync.Once
	started chan struct{}
}

func (r *recTurn) Send(ctx context.Context, rend runtime.Renderer, _, prompt string) error {
	r.mu.Lock()
	r.prompts = append(r.prompts, prompt)
	n := len(r.prompts)
	r.mu.Unlock()
	if n == 1 && r.gate != nil {
		r.first.Do(func() { close(r.started) })
		select {
		case <-r.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	rend.Resposta("ok " + strings.SplitN(prompt, "\n", 2)[0])
	return nil
}

func (r *recTurn) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.prompts...)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

const notice = "[subagents] Sub-agents finished:\n\n## t1 completed (2s)\nresultado A\n\nNo sub-agents running now.\n"

func onceFetch(text string) func() (string, bool) {
	var mu sync.Mutex
	done := false
	return func() (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return "", false
		}
		done = true
		return text, true
	}
}

func TestInitializeAdvertisesSubagentNoticesOnlyWhenEnabled(t *testing.T) {
	h := setup(t, newFakeTurn())
	h.send(t, MetInitialize, 1, map[string]any{"protocolVersion": 1})
	waitLines(t, h.out, 1)
	if strings.Contains(h.out.String(), SubagentNoticesCap) {
		t.Fatalf("capability advertised without being enabled: %s", h.out.String())
	}

	h2 := setup(t, newFakeTurn())
	h2.a.HabilitarAvisosSubagentes()
	h2.send(t, MetInitialize, 1, map[string]any{"protocolVersion": 1})
	waitLines(t, h2.out, 1)
	if !strings.Contains(h2.out.String(), `"`+SubagentNoticesCap+`":true`) || !strings.Contains(h2.out.String(), `"`+SubagentActivityCap+`":true`) {
		t.Fatalf("sub-agent capabilities missing: %s", h2.out.String())
	}
}

// The regression: in -acp the sub-agent results were lost. Now a notice runs
// as a turn of the parent, streamed to the client and closed by turnEnd.
func TestSubagentActivityIsTaggedAndToolCallClosesByChildID(t *testing.T) {
	h := setup(t, &recTurn{})
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)

	h.a.AvisarAtividadeSubagente("s-deadbeef", "t7", subagent.Evento{Tipo: subagent.EventoPensamento, Texto: "reasoning"})
	h.a.AvisarAtividadeSubagente("s-deadbeef", "t7", subagent.Evento{Tipo: subagent.EventoNota, Texto: "checking"})
	h.a.AvisarAtividadeSubagente("s-deadbeef", "t7", subagent.Evento{ID: "child-call", Tipo: subagent.EventoToolCall, Nome: "read_file", Args: `{"path":"README.md"}`, Executando: true})
	h.a.AvisarAtividadeSubagente("s-deadbeef", "t7", subagent.Evento{ID: "child-call", Tipo: subagent.EventoToolCall, Nome: "read_file", Args: `{"path":"README.md"}`, Texto: "file contents"})
	h.a.AvisarAtividadeSubagente("s-deadbeef", "t7", subagent.Evento{Tipo: subagent.EventoResposta, Texto: "done"})

	lines := readLines(t, h.out)
	if len(lines) != 6 {
		t.Fatalf("expected session creation plus five child activity updates, got %d: %s", len(lines), h.out.String())
	}
	wantUpdates := []string{"agent_thought_chunk", "agent_message_chunk", "tool_call", "tool_call_update", "agent_message_chunk"}
	wantKinds := []string{"thinking", "note", "tool_call", "tool_call", "assistant"}
	var callID string
	for i, want := range wantUpdates {
		update := lines[i+1].Params.Update
		if update.SessionUpdate != want {
			t.Fatalf("update %d = %q, want %q", i, update.SessionUpdate, want)
		}
		var meta map[string]struct {
			TaskID string `json:"taskId"`
			Kind   string `json:"kind"`
		}
		if err := json.Unmarshal(update.Meta, &meta); err != nil {
			t.Fatalf("update %d metadata: %v", i, err)
		}
		activity := meta[SubagentActivityMeta]
		if activity.TaskID != "t7" || activity.Kind != wantKinds[i] {
			t.Fatalf("update %d child metadata = %+v", i, activity)
		}
		if update.SessionUpdate == "tool_call" {
			callID = update.ToolCallID
			if update.Status != "in_progress" || update.Title != "read_file" {
				t.Fatalf("child tool start = %+v", update)
			}
		}
		if update.SessionUpdate == "tool_call_update" {
			if update.ToolCallID != callID || update.Status != "completed" || update.Content.Blocks[0].Text != "file contents" {
				t.Fatalf("child tool result = %+v", update)
			}
		}
	}
}

// The user's message to the child reaches ACP clients as tagged child activity,
// so the client routes it to the child transcript instead of the parent's.
func TestSubagentUserMessageIsTaggedChildActivity(t *testing.T) {
	h := setup(t, &recTurn{})
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)

	h.a.AvisarAtividadeSubagente("s-deadbeef", "t7", subagent.Evento{Tipo: subagent.EventoUsuario, Texto: "continue de onde parou"})

	lines := readLines(t, h.out)
	if len(lines) != 2 {
		t.Fatalf("expected session creation plus one child activity update, got %d: %s", len(lines), h.out.String())
	}
	update := lines[1].Params.Update
	if update.SessionUpdate != "agent_message_chunk" || update.Content.Blocks[0].Text != "continue de onde parou" {
		t.Fatalf("child activity update = %+v", update)
	}
	var meta map[string]struct {
		TaskID string `json:"taskId"`
		Kind   string `json:"kind"`
	}
	if err := json.Unmarshal(update.Meta, &meta); err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if activity := meta[SubagentActivityMeta]; activity.TaskID != "t7" || activity.Kind != "user" {
		t.Fatalf("child metadata = %+v", activity)
	}
}

func TestSubagentNoticeRunsParentTurnAndEndsWithTurnEnd(t *testing.T) {
	turn := &recTurn{}
	h := setup(t, turn)
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)

	h.a.AvisarSubagentes("s-deadbeef", onceFetch(notice))
	waitFor(t, func() bool { return strings.Contains(h.out.String(), TurnEndMeta) })

	if got := turn.got(); len(got) != 1 || got[0] != notice {
		t.Fatalf("parent turn prompt = %q", got)
	}
	out := h.out.String()
	iUser := strings.Index(out, `"sessionUpdate":"user_message_chunk"`)
	iAns := strings.Index(out, "ok [subagents]")
	iEnd := strings.Index(out, TurnEndMeta)
	if iUser < 0 || iAns < 0 || iUser > iAns || iAns > iEnd {
		t.Fatalf("expected user_message_chunk, answer, turnEnd in order:\n%s", out)
	}
	if !strings.Contains(out, `"`+TurnEndMeta+`":{"state":"completed"}`) {
		t.Fatalf("turnEnd state: %s", out)
	}
	// A second wake-up with nothing new runs no turn.
	h.a.AvisarSubagentes("s-deadbeef", onceFetch(""))
	time.Sleep(50 * time.Millisecond)
	if n := len(turn.got()); n != 1 {
		t.Fatalf("empty notice ran a turn (%d)", n)
	}
}

// A notice that arrives during a client turn waits for it to end.
func TestSubagentNoticeWaitsForClientTurn(t *testing.T) {
	turn := &recTurn{gate: make(chan struct{}), started: make(chan struct{})}
	h := setup(t, turn)
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)
	h.send(t, MetPrompt, 2, map[string]any{"sessionId": "s-deadbeef", "prompt": []map[string]any{{"type": "text", "text": "pedido"}}})
	<-turn.started

	h.a.AvisarSubagentes("s-deadbeef", onceFetch(notice))
	time.Sleep(50 * time.Millisecond)
	if n := len(turn.got()); n != 1 {
		t.Fatalf("notice overlapped the client turn (%d turns)", n)
	}
	close(turn.gate)
	waitFor(t, func() bool { return strings.Contains(h.out.String(), TurnEndMeta) })
	got := turn.got()
	if len(got) != 2 || got[0] != "pedido" || got[1] != notice {
		t.Fatalf("turn order = %q", got)
	}
}

// A client prompt that arrives during a notice turn is queued, not refused.
func TestClientPromptDuringNoticeTurnIsQueued(t *testing.T) {
	turn := &recTurn{gate: make(chan struct{}), started: make(chan struct{})}
	h := setup(t, turn)
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)
	h.a.AvisarSubagentes("s-deadbeef", onceFetch(notice))
	<-turn.started

	h.send(t, MetPrompt, 2, map[string]any{"sessionId": "s-deadbeef", "prompt": []map[string]any{{"type": "text", "text": "depois"}}})
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(h.out.String(), `"code":-32001`) {
		t.Fatalf("client prompt refused during notice turn: %s", h.out.String())
	}
	close(turn.gate)
	waitFor(t, func() bool { return len(turn.got()) == 2 && strings.Contains(h.out.String(), `"id":2,"result"`) })
	if got := turn.got(); got[0] != notice || got[1] != "depois" {
		t.Fatalf("turn order = %q", got)
	}
}

// Activity without a task id, or for a session the agent does not know, is
// dropped: nothing reaches the client and nothing panics.
func TestSubagentActivityIgnoredWithoutTaskOrSession(t *testing.T) {
	h := setup(t, &recTurn{})
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)

	h.a.AvisarAtividadeSubagente("s-deadbeef", "", subagent.Evento{Tipo: subagent.EventoNota, Texto: "x"})
	h.a.AvisarAtividadeSubagente("s-unknown", "t1", subagent.Evento{Tipo: subagent.EventoNota, Texto: "x"})

	if lines := readLines(t, h.out); len(lines) != 1 {
		t.Fatalf("only the session creation should be on the wire, got %d: %s", len(lines), h.out.String())
	}
}

// System events (compaction, output cut) are tagged child activity too.
func TestSubagentSystemEventIsTaggedChildActivity(t *testing.T) {
	h := setup(t, &recTurn{})
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)

	h.a.AvisarAtividadeSubagente("s-deadbeef", "t7", subagent.Evento{Tipo: subagent.EventoSistema, Texto: "Context compacted"})

	lines := readLines(t, h.out)
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d: %s", len(lines), h.out.String())
	}
	update := lines[1].Params.Update
	if update.SessionUpdate != "agent_message_chunk" || update.Content.Blocks[0].Text != "Context compacted" {
		t.Fatalf("update = %+v", update)
	}
	var meta map[string]struct {
		TaskID string `json:"taskId"`
		Kind   string `json:"kind"`
	}
	if err := json.Unmarshal(update.Meta, &meta); err != nil {
		t.Fatal(err)
	}
	if a := meta[SubagentActivityMeta]; a.TaskID != "t7" || a.Kind != "system" {
		t.Fatalf("meta = %+v", a)
	}
}

// failTurn fails its first n turns (error or panic) and then answers.
type failTurn struct {
	mu      sync.Mutex
	prompts []string
	failN   int
	panics  bool
}

func (f *failTurn) Send(ctx context.Context, rend runtime.Renderer, _, prompt string) error {
	f.mu.Lock()
	f.prompts = append(f.prompts, prompt)
	n := len(f.prompts)
	f.mu.Unlock()
	if n <= f.failN {
		if f.panics {
			panic("provider exploded")
		}
		return context.DeadlineExceeded
	}
	rend.Resposta("ok")
	return nil
}

func (f *failTurn) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.prompts...)
}

// A notice turn that fails (provider down, panic) is delivered again: the parent
// must not lose the sub-agent result because one attempt failed.
func TestSubagentNoticeIsRetriedAfterFailedTurn(t *testing.T) {
	for _, panics := range []bool{false, true} {
		old := noticeBackoff
		noticeBackoff = func(int) time.Duration { return 10 * time.Millisecond }
		turn := &failTurn{failN: 2, panics: panics}
		h := setup(t, turn)
		h.a.HabilitarAvisosSubagentes()
		h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
		waitLines(t, h.out, 1)

		h.a.AvisarSubagentes("s-deadbeef", onceFetch(notice))
		waitFor(t, func() bool { return len(turn.got()) == 3 })
		waitFor(t, func() bool { return strings.Contains(h.out.String(), `"`+TurnEndMeta+`":{"state":"completed"}`) })
		for i, p := range turn.got() {
			if p != notice {
				t.Fatalf("panics=%v attempt %d prompt = %q", panics, i, p)
			}
		}
		noticeBackoff = old
	}
}

// A retried notice is merged with results that finished meanwhile.
func TestSubagentNoticeRetryMergesNewResults(t *testing.T) {
	old := noticeBackoff
	noticeBackoff = func(int) time.Duration { return 10 * time.Millisecond }
	t.Cleanup(func() { noticeBackoff = old })
	turn := &failTurn{failN: 1}
	h := setup(t, turn)
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)

	var mu sync.Mutex
	texts := []string{"first", "second"}
	fetch := func() (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		if len(texts) == 0 {
			return "", false
		}
		t0 := texts[0]
		texts = texts[1:]
		return t0, true
	}
	h.a.AvisarSubagentes("s-deadbeef", fetch)
	waitFor(t, func() bool { return len(turn.got()) == 2 })
	got := turn.got()
	if got[0] != "first" || got[1] != "first\nsecond" {
		t.Fatalf("prompts = %q", got)
	}
}

// midTurn is a Turno that, like runtime.Session, pulls notices between its
// own rounds. Its first turn blocks until released, then asks for the notice.
type midTurn struct {
	recTurn
	src      func() (string, bool)
	released chan struct{}
}

func (m *midTurn) SetNoticeSource(f func() (string, bool)) {
	m.mu.Lock()
	m.src = f
	m.mu.Unlock()
}

func (m *midTurn) Send(ctx context.Context, rend runtime.Renderer, cwd, prompt string) error {
	m.mu.Lock()
	m.prompts = append(m.prompts, prompt)
	n := len(m.prompts)
	m.mu.Unlock()
	if n == 1 {
		close(m.started)
		select {
		case <-m.released:
		case <-ctx.Done():
			return ctx.Err()
		}
		m.mu.Lock()
		src := m.src
		m.mu.Unlock()
		if src != nil {
			if text, ok := src(); ok {
				rend.(runtime.RendererSteer).Entregue(text)
			}
		}
	}
	rend.Resposta("ok")
	return nil
}

// A result that finishes while the client's turn runs is handed to that turn
// and shown to the client once; the end of the turn starts no extra notice turn.
func TestSubagentNoticeDeliveredInsideRunningTurnStartsNoExtraTurn(t *testing.T) {
	turn := &midTurn{recTurn: recTurn{started: make(chan struct{})}, released: make(chan struct{})}
	h := setup(t, turn)
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)
	h.send(t, MetPrompt, 2, map[string]any{"sessionId": "s-deadbeef", "prompt": []map[string]any{{"type": "text", "text": "work"}}})
	<-turn.started

	h.a.AvisarSubagentes("s-deadbeef", onceFetch(notice))
	time.Sleep(50 * time.Millisecond)
	close(turn.released)
	waitFor(t, func() bool { return strings.Contains(h.out.String(), `"id":2`) })
	time.Sleep(100 * time.Millisecond)

	if got := turn.got(); len(got) != 1 || got[0] != "work" {
		t.Fatalf("prompts = %q (the notice must not start its own turn)", got)
	}
	out := h.out.String()
	if n := strings.Count(out, `"sessionUpdate":"user_message_chunk"`); n != 1 {
		t.Fatalf("user_message_chunk count = %d:\n%s", n, out)
	}
	if strings.Contains(out, TurnEndMeta) {
		t.Fatalf("no self-started turn expected:\n%s", out)
	}
}

func TestSubagentActivityCarriesParentAndDepth(t *testing.T) {
	h := setup(t, &recTurn{})
	h.a.HabilitarAvisosSubagentes()
	h.send(t, MetSessionNovo, 1, map[string]any{"cwd": t.TempDir()})
	waitLines(t, h.out, 1)

	h.a.AvisarAtividadeSubagenteDe("s-deadbeef", "t9", "t7", 2, subagent.Evento{Tipo: subagent.EventoNota, Texto: "from the grandchild"})
	h.a.AvisarAtividadeSubagenteDe("s-deadbeef", "t7", "", 1, subagent.Evento{Tipo: subagent.EventoNota, Texto: "from the child"})

	lines := readLines(t, h.out)
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %d: %s", len(lines), h.out.String())
	}
	type info struct {
		TaskID       string `json:"taskId"`
		ParentTaskID string `json:"parentTaskId"`
		Depth        int    `json:"depth"`
	}
	read := func(i int) info {
		var meta map[string]info
		if err := json.Unmarshal(lines[i].Params.Update.Meta, &meta); err != nil {
			t.Fatal(err)
		}
		return meta[SubagentActivityMeta]
	}
	if g := read(1); g.TaskID != "t9" || g.ParentTaskID != "t7" || g.Depth != 2 {
		t.Fatalf("grandchild meta = %+v", g)
	}
	if c := read(2); c.TaskID != "t7" || c.ParentTaskID != "" || c.Depth != 1 {
		t.Fatalf("child meta = %+v", c)
	}
	if strings.Contains(string(lines[2].Params.Update.Meta), "parentTaskId") {
		t.Fatalf("a child of the main conversation must not carry parentTaskId: %s", lines[2].Params.Update.Meta)
	}
}
