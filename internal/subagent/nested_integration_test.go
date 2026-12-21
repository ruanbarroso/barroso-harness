// Behavioral integration tests for NESTED sub-agents: root -> child -> grandchild.
//
// They only use the package's public seams (Novo, ConfigPai, Vincular, Spawn,
// SpawnCom, Mensagem, Cancelar, Fotos, Terminadas) plus the existing test
// helpers (waitState) and a mocked httptest provider. Nothing here depends on
// HOW the nested capability is wired internally: every claim is observed
// either on the root manager's tasks or on the requests the provider receives.
//
// The mock identifies WHO is talking by markers placed in each agent's prompt:
//
//	[[FILHO]]   the child (launched by the root through the manager)
//	[[NETO]]    the grandchild (launched by the child via the `subagent` tool)
//	[[BISNETO]] a great-grandchild that must never exist
//
// Script of the mock provider:
//   - child, no tool result yet:   calls the `subagent` tool with a [[NETO]] prompt
//   - child, launched, no result:  ends the turn with a "waiting" text (premature)
//   - child, result delivered:     answers "FILHO-ENCAMINHA <grandchild result>"
//   - grandchild:                  answers nestedNetoResult (optionally delayed/blocked)
package subagent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
)

const (
	nestedChildPrompt = "[[FILHO]] delegate the work to a sub-agent with the subagent tool, then report what it returns"
	nestedNetoPrompt  = "[[NETO]] produce a short report"
	nestedNetoResult  = "NETO-RESULT-7431"
	nestedForward     = "FILHO-ENCAMINHA " + nestedNetoResult
	nestedWaiting     = "FILHO-AGUARDANDO"
	nestedTimeout     = 5 * time.Second
)

type nestedReq struct {
	Model string `json:"model"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// nestedCall is one request as the provider saw it.
type nestedCall struct {
	Agent   string // "filho", "neto", "bisneto" or "" (unidentified)
	Model   string
	Auth    string
	Path    string
	Tools   []string
	Body    string
	HasTool bool // the history already holds a tool result
}

// String keeps failure messages short: the request body is omitted.
func (c nestedCall) String() string {
	return fmt.Sprintf("{agent=%q model=%q tools=%d subagent=%v hasToolResult=%v}",
		c.Agent, c.Model, len(c.Tools), c.offers("subagent"), c.HasTool)
}

func (c nestedCall) offers(name string) bool {
	for _, n := range c.Tools {
		if n == name {
			return true
		}
	}
	return false
}

// offersDelegation reports any tool of the subagent family.
func (c nestedCall) offersDelegation() bool {
	for _, n := range c.Tools {
		if n == "subagent" || strings.HasPrefix(n, "subagent_") {
			return true
		}
	}
	return false
}

type nestedProvider struct {
	mu    sync.Mutex
	calls []nestedCall

	netoDelay         time.Duration
	netoBlock         chan struct{} // non-nil: the grandchild answers only after release()
	netoCallsSubagent bool          // the grandchild tries to delegate anyway

	netoStarted  chan struct{}
	startedOnce  sync.Once
	netoAborted  chan struct{} // closed when a grandchild request is abandoned by the client
	abortedOnce  sync.Once
	releaseOnce  sync.Once
	netoAnswered time.Time // set right BEFORE the grandchild's answer is written
}

func (p *nestedProvider) release() {
	if p.netoBlock != nil {
		p.releaseOnce.Do(func() { close(p.netoBlock) })
	}
}

func nestedIdentify(v nestedReq) string {
	for _, m := range v.Messages {
		if m.Role != "user" {
			continue
		}
		s := string(m.Content)
		switch {
		case strings.Contains(s, "[[BISNETO]]"):
			return "bisneto"
		case strings.Contains(s, "[[NETO]]"):
			return "neto"
		case strings.Contains(s, "[[FILHO]]"):
			return "filho"
		}
	}
	return ""
}

func (p *nestedProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var v nestedReq
	_ = json.Unmarshal(body, &v)
	call := nestedCall{
		Agent: nestedIdentify(v), Model: v.Model, Auth: r.Header.Get("Authorization"),
		Path: r.URL.Path, Body: string(body),
	}
	for _, tl := range v.Tools {
		call.Tools = append(call.Tools, tl.Function.Name)
	}
	for _, m := range v.Messages {
		if m.Role == "tool" {
			call.HasTool = true
		}
	}
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()

	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(payload any) {
		b, _ := json.Marshal(payload)
		_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}
	text := func(s string) {
		emit(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": s}}}})
	}
	delegate := func(prompt string) {
		args, _ := json.Marshal(map[string]any{"prompts": []string{prompt}})
		emit(map[string]any{"choices": []map[string]any{{
			"delta": map[string]any{"tool_calls": []map[string]any{{
				"index": 0, "id": "call_nested", "type": "function",
				"function": map[string]any{"name": "subagent", "arguments": string(args)},
			}}},
		}}})
	}
	finish := func() {
		emit(map[string]any{
			"choices": []map[string]any{{"delta": map[string]any{}, "finish_reason": "stop"}},
			"usage":   map[string]any{"prompt_tokens": 42, "completion_tokens": 7},
		})
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}

	switch call.Agent {
	case "filho":
		hasResult := strings.Contains(call.Body, nestedNetoResult)
		switch {
		case !call.HasTool && !hasResult:
			delegate(nestedNetoPrompt)
		case hasResult:
			text(nestedForward)
		default:
			text(nestedWaiting)
		}
	case "neto":
		p.startedOnce.Do(func() {
			if p.netoStarted != nil {
				close(p.netoStarted)
			}
		})
		var wait <-chan time.Time
		if p.netoDelay > 0 {
			wait = time.After(p.netoDelay)
		}
		if p.netoBlock != nil || wait != nil {
			select {
			case <-p.netoBlock: // nil channel blocks forever: only the other cases fire
			case <-wait:
			case <-r.Context().Done():
				p.abortedOnce.Do(func() { close(p.netoAborted) })
				return
			case <-time.After(15 * time.Second):
				return
			}
		}
		if p.netoCallsSubagent && !call.HasTool {
			delegate("[[BISNETO]] should never run")
		} else {
			p.mu.Lock()
			p.netoAnswered = time.Now()
			p.mu.Unlock()
			text(nestedNetoResult)
		}
	case "bisneto":
		text("BISNETO-RESULT")
	default:
		text("unexpected agent")
	}
	finish()
}

func (p *nestedProvider) snapshot() []nestedCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]nestedCall(nil), p.calls...)
}

func (p *nestedProvider) callsOf(agent string) []nestedCall {
	var out []nestedCall
	for _, c := range p.snapshot() {
		if c.Agent == agent {
			out = append(out, c)
		}
	}
	return out
}

// bodyContains reports whether any request of agent carried text in its payload.
func (p *nestedProvider) bodyContains(agent, text string) bool {
	for _, c := range p.callsOf(agent) {
		if strings.Contains(c.Body, text) {
			return true
		}
	}
	return false
}

func nestedWaitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(nestedTimeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

// newNestedWorld builds the mocked provider, the root manager and its config.
// block=true holds the grandchild's answer until p.release() (or cancellation).
func newNestedWorld(t *testing.T, delay time.Duration, block bool) (*nestedProvider, *Gerente, config.Config) {
	t.Helper()
	p := &nestedProvider{
		netoDelay:   delay,
		netoStarted: make(chan struct{}),
		netoAborted: make(chan struct{}),
	}
	if block {
		p.netoBlock = make(chan struct{})
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	t.Cleanup(p.release) // runs BEFORE srv.Close (LIFO): no handler is left hanging
	cfg := config.Config{
		CurrentProvider: "fake",
		Providers: map[string]*config.Provider{
			"fake": {BaseURL: srv.URL, APIKey: "nested-key", Protocol: config.ProtocoloChatCompletions},
		},
		Model:     "root-model",
		Janela:    100_000,
		MaxTokens: 512,
	}
	g := Novo(Config{Nome: "subagent"})
	g.Vincular(context.Background())
	g.ConfigPai(cfg)
	return p, g, cfg
}

// nestedTask finds the root manager's task by its prompt.
func nestedTask(g *Gerente, marker string) (Tarefa, bool) {
	for _, tk := range g.Fotos() {
		if strings.Contains(tk.Prompt, marker) {
			return tk, true
		}
	}
	return Tarefa{}, false
}

// ── root -> child -> grandchild, result forwarded to the root ───────────────

func TestNestedChildDelegatesGrandchildAndForwardsItsResultToRoot(t *testing.T) {
	p, g, _ := newNestedWorld(t, 150*time.Millisecond, false)

	id, err := g.Spawn(nil, nestedChildPrompt)
	if err != nil {
		t.Fatalf("root could not create the child: %v", err)
	}
	cp := waitState(t, g, id, Completed, Failed, Cancelled)
	if cp.Estado != Completed {
		t.Fatalf("child should complete, state %s error %q", cp.Estado, cp.Erro)
	}

	// The child used its own `subagent` tool: a grandchild request reached the provider.
	if len(p.callsOf("neto")) == 0 {
		t.Fatalf("the child never produced a grandchild; requests: %+v", p.snapshot())
	}
	// The child was offered the delegation tool on its very first request.
	filho := p.callsOf("filho")
	if len(filho) == 0 || !filho[0].offers("subagent") {
		t.Fatalf("the child's first request should offer the subagent tool: %+v", filho)
	}

	// The grandchild's result reached the child BEFORE the child completed,
	// without the child polling: a later child request carries it.
	if !p.bodyContains("filho", nestedNetoResult) {
		t.Fatal("the child never received the grandchild's result")
	}
	p.mu.Lock()
	answeredAt := p.netoAnswered
	p.mu.Unlock()
	if answeredAt.IsZero() {
		t.Fatal("the grandchild never answered")
	}
	if cp.TerminadaEm.Before(answeredAt) {
		t.Fatalf("child completed (%s) before the grandchild answered (%s)", cp.TerminadaEm, answeredAt)
	}

	// The child forwards the grandchild's result to the root.
	if !strings.Contains(cp.Resultado, nestedForward) {
		t.Fatalf("root's view of the child result must carry the forwarded grandchild result, got %q", cp.Resultado)
	}
	var delivered *Tarefa
	for _, tk := range g.Terminadas() {
		tk := tk
		if tk.ID == id {
			delivered = &tk
		}
	}
	if delivered == nil || !strings.Contains(delivered.Resultado, nestedNetoResult) {
		t.Fatalf("the root must be notified of the child with the forwarded result: %+v", delivered)
	}
	if notice := AvisoTerminadas([]Tarefa{*delivered}, 0); !strings.Contains(notice, nestedNetoResult) {
		t.Fatalf("the root notice must carry the forwarded result:\n%s", notice)
	}
}

// The child must not end its life with the grandchild still unaccounted for:
// even when the model ends its turn right after launching (the mock does), the
// child stays running until the grandchild's result arrives.
func TestNestedChildStaysRunningWhileGrandchildIsPending(t *testing.T) {
	p, g, _ := newNestedWorld(t, 0, true)

	id, err := g.Spawn(nil, nestedChildPrompt)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.netoStarted:
	case <-time.After(nestedTimeout):
		t.Fatalf("the grandchild never started; requests: %+v", p.snapshot())
	}
	// Give the child time to (prematurely) end its turn after launching.
	nestedWaitFor(t, "child to end its first turn after launching", func() bool {
		for _, c := range p.callsOf("filho") {
			if c.HasTool {
				return true
			}
		}
		return false
	})
	time.Sleep(150 * time.Millisecond)
	if cp, _ := g.snapshot(id); cp.Estado != Running {
		t.Fatalf("child must keep running while its grandchild is pending, state %s (result %q)", cp.Estado, cp.Resultado)
	}

	p.release()
	cp := waitState(t, g, id, Completed, Failed, Cancelled)
	if cp.Estado != Completed || !strings.Contains(cp.Resultado, nestedForward) {
		t.Fatalf("after the grandchild answers the child must forward it: state %s result %q err %q", cp.Estado, cp.Resultado, cp.Erro)
	}
}

// ── grandchild has no delegation ────────────────────────────────────────────

func TestNestedGrandchildDoesNotGetSubagentTools(t *testing.T) {
	p, g, _ := newNestedWorld(t, 0, false)
	id, err := g.Spawn(nil, nestedChildPrompt)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, g, id, Completed, Failed, Cancelled)

	neto := p.callsOf("neto")
	if len(neto) == 0 {
		t.Fatalf("no grandchild request seen: %+v", p.snapshot())
	}
	for i, c := range neto {
		if len(c.Tools) == 0 {
			t.Fatalf("grandchild request %d offered no tools at all (it should keep the built-ins)", i)
		}
		if c.offersDelegation() {
			t.Fatalf("grandchild request %d offered a delegation tool: %v", i, c.Tools)
		}
		if !c.offers("list") {
			t.Fatalf("grandchild request %d lost the built-ins: %v", i, c.Tools)
		}
	}
}

// Even if a (misbehaving) grandchild model asks for `subagent`, no great-grandchild appears.
func TestNestedGrandchildCannotSpawnEvenIfItTries(t *testing.T) {
	p, g, _ := newNestedWorld(t, 0, false)
	p.netoCallsSubagent = true
	id, err := g.Spawn(nil, nestedChildPrompt)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, g, id, Completed, Failed, Cancelled)
	if n := len(p.callsOf("bisneto")); n != 0 {
		t.Fatalf("a great-grandchild ran (%d requests): nesting must stop at the grandchild", n)
	}
	if len(p.callsOf("neto")) == 0 {
		t.Fatal("the grandchild never ran")
	}
}

// ── configuration / model inheritance ───────────────────────────────────────

func TestNestedGrandchildInheritsChildConfigAndModel(t *testing.T) {
	p, g, cfg := newNestedWorld(t, 0, false)

	// The child runs on a different model of the same provider; the
	// grandchild must inherit the CHILD's model, not fall back to the root's.
	childCfg := cfg
	childCfg.Model = "child-model"
	id, err := g.SpawnCom(nil, nestedChildPrompt, childCfg)
	if err != nil {
		t.Fatal(err)
	}
	cp := waitState(t, g, id, Completed, Failed, Cancelled)
	if cp.Estado != Completed {
		t.Fatalf("child state %s error %q", cp.Estado, cp.Erro)
	}
	if cp.Modelo != "child-model" {
		t.Fatalf("child task model = %q", cp.Modelo)
	}

	filho, neto := p.callsOf("filho"), p.callsOf("neto")
	if len(filho) == 0 || len(neto) == 0 {
		t.Fatalf("expected child and grandchild requests, got %d/%d", len(filho), len(neto))
	}
	for i, c := range filho {
		if c.Model != "child-model" {
			t.Fatalf("child request %d model = %q", i, c.Model)
		}
	}
	for i, c := range neto {
		if c.Model != "child-model" {
			t.Fatalf("grandchild request %d model = %q, want the child's model", i, c.Model)
		}
		// Same provider endpoint and credentials as the child.
		if c.Path != filho[0].Path {
			t.Fatalf("grandchild request %d path %q differs from the child's %q", i, c.Path, filho[0].Path)
		}
		if c.Auth == "" || c.Auth != filho[0].Auth {
			t.Fatalf("grandchild request %d credentials %q differ from the child's %q", i, c.Auth, filho[0].Auth)
		}
	}
}

func TestNestedGrandchildInheritsRootModelByDefault(t *testing.T) {
	p, g, _ := newNestedWorld(t, 0, false)
	id, err := g.Spawn(nil, nestedChildPrompt)
	if err != nil {
		t.Fatal(err)
	}
	waitState(t, g, id, Completed, Failed, Cancelled)
	neto := p.callsOf("neto")
	if len(neto) == 0 {
		t.Fatal("no grandchild request")
	}
	for i, c := range neto {
		if c.Model != "root-model" {
			t.Fatalf("grandchild request %d model = %q, want root-model", i, c.Model)
		}
		if !strings.Contains(c.Auth, "nested-key") {
			t.Fatalf("grandchild request %d did not carry the inherited API key: %q", i, c.Auth)
		}
	}
}

// ── messages while the child waits for the grandchild ───────────────────────

func TestNestedMessageToChildWhileWaitingForGrandchildIsNotLost(t *testing.T) {
	p, g, _ := newNestedWorld(t, 0, true)

	id, err := g.Spawn(nil, nestedChildPrompt)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.netoStarted:
	case <-time.After(nestedTimeout):
		t.Fatalf("the grandchild never started; requests: %+v", p.snapshot())
	}
	if cp, _ := g.snapshot(id); cp.Estado != Running {
		t.Fatalf("child should be running while waiting, state %s", cp.Estado)
	}

	const marker = "[[MSG-DURANTE-ESPERA]]"
	if err := g.Mensagem(id, marker); err != nil {
		t.Fatalf("a message to a child waiting for its grandchild must be accepted: %v", err)
	}
	// Informational: whether the child consumed it while still waiting.
	early := false
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) && !early {
		early = p.bodyContains("filho", marker)
		time.Sleep(5 * time.Millisecond)
	}
	t.Logf("message seen by the child while the grandchild was still pending: %v", early)

	p.release()
	cp := waitState(t, g, id, Completed, Failed, Cancelled)
	if cp.Estado != Completed {
		t.Fatalf("child should complete, state %s error %q", cp.Estado, cp.Erro)
	}
	if !p.bodyContains("filho", marker) {
		t.Fatal("the message sent during the wait never reached the child's conversation")
	}
	if !strings.Contains(cp.Resultado, nestedForward) {
		t.Fatalf("the grandchild result must still be forwarded after the message: %q", cp.Resultado)
	}
	var users []string
	for _, e := range cp.Conversa() {
		if e.Tipo == EventoUsuario {
			users = append(users, e.Texto)
		}
	}
	if len(users) != 1 || users[0] != marker {
		t.Fatalf("the root's message should be recorded once in the child's conversation: %v", users)
	}
}

// ── cancellation ────────────────────────────────────────────────────────────

func nestedExpectAborted(t *testing.T, p *nestedProvider) {
	t.Helper()
	select {
	case <-p.netoAborted:
	case <-time.After(nestedTimeout):
		t.Fatal("the grandchild's in-flight request was not aborted when the child was cancelled")
	}
}

func TestNestedCancellingChildCancelsGrandchild(t *testing.T) {
	p, g, _ := newNestedWorld(t, 0, true)
	id, err := g.Spawn(nil, nestedChildPrompt)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.netoStarted:
	case <-time.After(nestedTimeout):
		t.Fatalf("the grandchild never started; requests: %+v", p.snapshot())
	}
	if !g.Cancelar(id) {
		t.Fatal("Cancelar should return true for a child waiting on its grandchild")
	}
	cp := waitState(t, g, id, Cancelled, Completed, Failed)
	if cp.Estado != Cancelled {
		t.Fatalf("child state = %s (error %q), want cancelled", cp.Estado, cp.Erro)
	}
	nestedExpectAborted(t, p)
	// Nothing resumes the cancelled child later.
	time.Sleep(100 * time.Millisecond)
	if cp, _ := g.snapshot(id); cp.Estado != Cancelled {
		t.Fatalf("a cancelled child must stay cancelled, state %s", cp.Estado)
	}
}

func TestNestedCancellingRootContextCancelsWholeTree(t *testing.T) {
	p, g, _ := newNestedWorld(t, 0, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.Vincular(ctx)

	id, err := g.Spawn(nil, nestedChildPrompt)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.netoStarted:
	case <-time.After(nestedTimeout):
		t.Fatalf("the grandchild never started; requests: %+v", p.snapshot())
	}
	cancel()
	cp := waitState(t, g, id, Cancelled, Completed, Failed)
	if cp.Estado != Cancelled {
		t.Fatalf("child state = %s (error %q), want cancelled", cp.Estado, cp.Erro)
	}
	nestedExpectAborted(t, p)
}
