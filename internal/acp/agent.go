// ACP v1 (Agent Client Protocol) agent for Barroso Harness, spoken over stdio
// as newline-delimited JSON-RPC. The package is the server: a CLIENT (editor,
// Zed, our own CLI) launches the process and drives the turns.
//
// Implemented surface, and only this — each method exists because a real ACP
// client sends it, and the absence of the others is a decision, not an
// oversight:
//
//	initialize     → protocolVersion 1
//	session/new    → creates a session with cwd; id "s-<8hex>"
//	session/prompt → turn; session/update notifications during, response at the end
//	session/cancel → cancels that session's in-flight turn (request or notification)
//	session/load   → reopens a recorded session, replaying its history
//	session/resume → the same without the replay
//	session/set_config_option, session/set_model → model / reasoning effort
//	                 of the session (config_options.go)
//
// The rest of the protocol (session/list, authenticate, request_permission)
// was left out on purpose: the harness runs in YOLO — there is nothing to
// approve. Adding a new method is cheap; faking a capability the runtime
// lacks is not.
//
// Concurrency: the Handle loop reads sequentially, but session/prompt
// dispatches the turn on a goroutine — that is what lets session/cancel arrive
// mid-turn. Every write to the wire goes through writeMu, otherwise two JSON
// lines would interleave.
package acp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/dealer"
	"github.com/ruanbarroso/barroso-harness/internal/runtime"
	"github.com/ruanbarroso/barroso-harness/internal/store"
)

// Turno is the testable seam of the runtime: the only thing the agent needs
// from a session is to run a turn. runtime.Session satisfies the interface
// without an adapter (same signature), and tests inject a fake that emits
// deterministic events and honours the ctx.
type Turno interface {
	Send(ctx context.Context, r runtime.Renderer, cwd string, prompt string) error
}

// ACP methods served. Exported for anyone who wants to route before Handle.
const (
	MetInitialize  = "initialize"
	MetSessionNovo = "session/new"
	MetPrompt      = "session/prompt"
	MetCancel      = "session/cancel"
	MetLoad        = "session/load"
	MetResume      = "session/resume"
)

// Carregador reopens a recorded session by id. It returns an error when the
// session does not exist or cannot be read. Optional: without it the agent
// announces loadSession=false and refuses session/load.
type Carregador func(cfg config.Config, id string) (Turno, error)

// withHistory is what the agent needs from a Turno to replay the conversation
// to the client on session/load. runtime.Session satisfies it without an
// adapter.
type withHistory interface {
	History() []dealer.Mensagem
}

// session holds an ACP client's turn and the cancellation of the in-flight turn.
type session struct {
	id     string
	cwd    string
	turn   Turno
	cancel context.CancelFunc // nil while no turn is running
	// idle is closed when the client turn (cancel) ends; nil while none runs.
	idle chan struct{}
	// queue holds the session/prompts accepted while the session was busy
	// (prompt_queue.go); closed is set by FecharSessao. Both under Agente.mu.
	queue  []*queuedPrompt
	closed bool

	// Sub-agent notices (subagent_notice.go): the turn the agent started on
	// its own, its end signal, the wake-up channel of the delivery loop and
	// the source of the notice text.
	autoCancel context.CancelFunc
	autoIdle   chan struct{}
	wake       chan struct{}
	fetch      func() (string, bool)
	// retryText is a notice whose turn failed and must be delivered again (and
	// retryMark whether it is in the history already); noticeRetries counts the consecutive failures (subagent_notice.go).
	retryText     string
	retryMark     *runtime.PromptMark
	noticeRetries int

	// cancelled holds prompts cancelled with a self-started turn, answered when
	// it has ended. pendingCfg is a model/effort change asked during it.
	cancelled  []*queuedPrompt
	pendingCfg *config.Config

	// childRenderers keep tool-call IDs stable between each child's start and result.
	childRenderers map[string]*acpRenderer
}

// Agente is the ACP server. It is born with the config captured in Novo
// (determinism: session/new does NOT re-read the disk, so tests do not depend
// on ~/.barroso-harness) and a turn factory — the production one wraps
// runtime.NewSession, the test one returns a fake.
type Agente struct {
	cfg     config.Config
	log     func(string) // optional; nil = silent
	Fabrica func(config.Config) (Turno, string)
	// Carregar reopens a recorded session (session/load). nil = loadSession false.
	Carregar Carregador
	// AposCarregar, when set, runs once a session reopened by session/load is
	// registered (and, if it was already live, again on each load). The host
	// uses it to deliver sub-agent results that were pending when the previous
	// process died: AvisarSubagentes ignores sessions that are not registered.
	AposCarregar func(sessionID string)

	// NewSessionWith and LoadSessionWith, when set, replace Fabrica and
	// Carregar for a host that needs what the client asked of the session.
	NewSessionWith  func(config.Config, SessionSetup) (Turno, string)
	LoadSessionWith func(config.Config, string, SessionSetup) (Turno, error)

	mu       sync.Mutex
	shutting bool // Desligar was called
	sessions map[string]*session

	writeMu sync.Mutex   // serializes writes to the wire
	seq     atomic.Int64 // process-unique tool call ids; aligned on 386
	running sync.WaitGroup
	// compaction: the client advertised clientCapabilities.session.compaction
	// in initialize, so compaction_update may be sent (see Guardrail).
	compaction atomic.Bool
	// subNotices: the host delivers sub-agent notices and live child events.
	subNotices atomic.Bool
	// wire is the writer of the Handle loop, used by turns the agent starts on
	// its own (sub-agent notices), which have no request to answer.
	wire io.Writer

	// Catalogo fetches the provider's model list for configOptions; nil =
	// dealer.Modelos. A seam for tests.
	Catalogo func(ctx context.Context, baseURL, apiKey string) ([]dealer.CatalogModel, error)
	catalog  catalogCache
}

// Novo creates the agent over cfg, with the production factory.
func Novo(cfg config.Config) *Agente {
	a := &Agente{
		cfg:      cfg,
		sessions: map[string]*session{},
		Fabrica:  runtimeTurn,
	}
	return a
}

// NovoComFabrica creates the agent with another turn factory (tests, embedded
// harness, alternative engine).
func NovoComFabrica(cfg config.Config, factory func(config.Config) (Turno, string)) *Agente {
	a := Novo(cfg)
	if factory != nil {
		a.Fabrica = factory
	}
	return a
}

// RegistrarLog turns on the diagnostic log (nil turns it off).
func (a *Agente) RegistrarLog(f func(string)) { a.log = f }

// ComLog is the fluent form of RegistrarLog.
func (a *Agente) ComLog(f func(string)) *Agente { a.RegistrarLog(f); return a }

func (a *Agente) logf(format string, args ...any) {
	if a.log == nil {
		return
	}
	a.log(fmt.Sprintf(format, args...))
}

// runtimeTurn is the production factory: one runtime.Session per ACP session,
// with a fresh id. The (Turno, id) pair lets tests pick the id too.
func runtimeTurn(cfg config.Config) (Turno, string) {
	return runtime.NewSession(cfg), newSessionID()
}

// newSessionID returns "s-" + 8 hex digits (32 bits of randomness).
func newSessionID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Kernel randomness is reliable on the target platforms; if it still
		// fails, the clock keeps ids unique without panicking.
		binary.LittleEndian.PutUint32(b[:], uint32(time.Now().UnixNano()))
	}
	return "s-" + hex.EncodeToString(b[:])
}

// Handle serves the protocol until the reader ends, the ctx is cancelled or a
// write fails. Client EOF is a CLEAN shutdown: it returns nil.
//
// A malformed line does not kill the loop (it is logged and ignored) — a
// client that sent garbage on one line should not bring the whole agent down.
// Only a line above the 8 MiB cap (the scanner's ErrTooLong) ends it.
func (a *Agente) Handle(ctx context.Context, r io.Reader, w io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.Lock()
	a.wire = w
	a.mu.Unlock()
	sc := NovoScanner(r)
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		req, ok, err := DecodificarLinha(sc.Bytes())
		if err != nil {
			// Invalid JSON: we do not know the id, so there is no one to answer.
			a.logf("acp: malformed line ignored: %v", err)
			continue
		}
		if !ok {
			continue
		}
		if err := a.dispatch(ctx, w, req); err != nil {
			return err
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	return ctx.Err()
}

// dispatch handles one request. The only inbound notification is
// session/cancel (ACP defines it as one); the others are ignored.
func (a *Agente) dispatch(ctx context.Context, w io.Writer, req Request) error {
	if !req.TemID() {
		if req.Method == MetCancel {
			return a.cancel(w, req)
		}
		a.logf("acp: client notification ignored: %s", req.Method)
		return nil
	}
	switch req.Method {
	case MetInitialize:
		return a.initialize(w, req)
	case MetSessionNovo:
		return a.newSession(w, req)
	case MetPrompt:
		return a.prompt(ctx, w, req)
	case MetCancel:
		return a.cancel(w, req)
	case MetLoad, MetResume:
		// Both reopen the recorded session under the same id; only load
		// replays it.
		return a.loadSession(w, req)
	case MetSetConfig:
		return a.setConfigOption(w, req)
	case MetSetModel:
		return a.setModel(w, req)
	default:
		a.logf("acp: unknown method: %s", req.Method)
		return WriteError(w, req.ID, CodMetodo, "method not found: "+req.Method)
	}
}

// ── initialize ─────────────────────────────────────────────────────────────

func (a *Agente) initialize(w io.Writer, req Request) error {
	// Missing params are tolerable: the client may send {} or nothing. An
	// unrecognizable protocolVersion is not honoured — the default 1 applies.
	var p struct {
		ProtocolVersion    any            `json:"protocolVersion"`
		ClientCapabilities map[string]any `json:"clientCapabilities"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return WriteError(w, req.ID, CodParams, "invalid params: "+err.Error())
		}
	}
	// The only version this agent speaks: a client asking for a newer one is
	// told 1, as the protocol requires.
	const v = 1
	// Omitted or null means unsupported; {} advertises the whole contract.
	sess, _ := p.ClientCapabilities["session"].(map[string]any)
	a.compaction.Store(sess != nil && sess["compaction"] != nil)
	caps := map[string]any{
		"loadSession": a.canLoad(),
	}
	if a.NewSessionWith != nil {
		caps["mcpCapabilities"] = map[string]any{"http": true, "sse": false}
	}
	meta := map[string]any{PromptQueueCap: true, TurnStartMeta: true}
	if a.subNotices.Load() {
		meta[SubagentNoticesCap] = true
		meta[SubagentActivityCap] = true
	}
	caps["_meta"] = meta
	return a.respond(w, NovaResposta(req.ID, map[string]any{
		"protocolVersion":   v,
		"agentCapabilities": caps,
		"authMethods":       []any{},
	}))
}

// ── session/new ────────────────────────────────────────────────────────────

func (a *Agente) newSession(w io.Writer, req Request) error {
	var p struct {
		CWD string `json:"cwd"`
		// Model is an extension: a model id (same provider) for this session
		// only, instead of the agent's default. Sub-agents inherit it.
		Model      string      `json:"model"`
		MCPServers []MCPServer `json:"mcpServers"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return WriteError(w, req.ID, CodParams, "invalid params: "+err.Error())
		}
	}
	cfg, err := runtime.ResolveModel(context.Background(), a.cfg, p.Model, a.Catalogo)
	if err != nil {
		return WriteError(w, req.ID, CodParams, err.Error())
	}
	cwd := p.CWD
	if cwd == "" {
		// An empty cwd is not an invalid session: the client may not know where
		// it is. Assume the process directory — worst case, the turn fails
		// because of the tools and the client fixes it with another session.
		if d, err := os.Getwd(); err == nil {
			cwd = d
		} else {
			cwd = "."
		}
	}
	var turn Turno
	var id string
	if a.NewSessionWith != nil {
		turn, id = a.NewSessionWith(cfg, SessionSetup{CWD: cwd, MCPServers: p.MCPServers})
	} else {
		turn, id = a.Fabrica(cfg)
	}
	a.mu.Lock()
	// An id collision is unlikely (32 bits), but a repeated id would overwrite
	// a live session; spinning until a free one is found is cheap.
	for _, exists := a.sessions[id]; exists; {
		id = newSessionID()
		_, exists = a.sessions[id]
	}
	s := &session{id: id, cwd: cwd, turn: turn}
	a.sessions[id] = s
	a.mu.Unlock()
	a.logf("acp: session %s created in %s", id, cwd)
	res := a.sessionState(s)
	res["sessionId"] = id
	return a.respond(w, NovaResposta(req.ID, res))
}

// ── session/load ───────────────────────────────────────────────────────────

// loadSession reopens a recorded session. Per the protocol, on session/load
// (not on session/resume) the agent REPLAYS
// the conversation to the client as session/update notifications —
// user_message_chunk, agent_message_chunk and tool_call — and only then
// responds. That way the editor redraws the history without keeping state of
// its own.
//
// A session already live in this process is reused (the log is not reopened
// over an in-flight turn); a session unknown on disk is a -32602 error with
// the id.
func (a *Agente) loadSession(w io.Writer, req Request) error {
	if !a.canLoad() {
		return WriteError(w, req.ID, CodMetodo, "session/load not supported (loadSession=false)")
	}
	var p struct {
		SessionID  string      `json:"sessionId"`
		CWD        string      `json:"cwd"`
		MCPServers []MCPServer `json:"mcpServers"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return WriteError(w, req.ID, CodParams, "invalid params: "+err.Error())
		}
	}
	if p.SessionID == "" {
		return WriteError(w, req.ID, CodParams, "invalid params: sessionId is required")
	}
	cwd := p.CWD
	if cwd == "" {
		if d, err := os.Getwd(); err == nil {
			cwd = d
		} else {
			cwd = "."
		}
	}

	a.mu.Lock()
	live, ok := a.sessions[p.SessionID]
	a.mu.Unlock()
	var turn Turno
	if ok {
		a.mu.Lock()
		busy := live.cancel != nil || live.autoCancel != nil
		a.mu.Unlock()
		if busy {
			return WriteError(w, req.ID, CodTurnoRodando, "turn in progress in this session")
		}
		turn = live.turn
	} else {
		var t Turno
		var err error
		if a.LoadSessionWith != nil {
			t, err = a.LoadSessionWith(a.cfg, p.SessionID, SessionSetup{CWD: cwd, MCPServers: p.MCPServers})
		} else {
			t, err = a.Carregar(a.cfg, p.SessionID)
		}
		if err != nil {
			// A lock (or other transient failure) is NOT a missing session.
			// Answering -32602 made the connector fall back to session/new and
			// overwrite the conversation's session id: silent amnesia. A
			// distinct code and message tell the client to retry the same id.
			if errors.Is(err, store.ErrTransitorio) {
				a.logf("acp: session %s: transient load failure: %v", p.SessionID, err)
				return WriteError(w, req.ID, CodTransitorio, "session temporarily unavailable, retry session/load with the SAME id (do not create a new session): "+p.SessionID+": "+errorMessage(err))
			}
			return WriteError(w, req.ID, CodParams, "session not loaded: "+p.SessionID+": "+errorMessage(err))
		}
		turn = t
		a.mu.Lock()
		a.sessions[p.SessionID] = &session{id: p.SessionID, cwd: cwd, turn: turn}
		a.mu.Unlock()
	}

	if h, ok := turn.(withHistory); ok && req.Method == MetLoad {
		a.replay(w, p.SessionID, h.History())
	}
	a.logf("acp: session %s loaded in %s", p.SessionID, cwd)
	loaded, _ := a.lookupSession(p.SessionID)
	err := a.respond(w, NovaResposta(req.ID, a.sessionState(loaded)))
	// After the response, so the client already knows the session when a
	// pending notice (sub-agents that died with the old process) starts a turn.
	if err == nil && a.AposCarregar != nil {
		a.AposCarregar(p.SessionID)
	}
	return err
}

// replay emits the transcript as notifications, in order. A tool_call and its
// result become a single tool_call with the final status and the output as
// content — the same format the client received live.
func (a *Agente) replay(w io.Writer, sessionID string, h []dealer.Mensagem) {
	r := &acpRenderer{a: a, w: w, session: sessionID}
	ids := map[string]string{} // ToolID from the log → emitted toolCallId
	for _, m := range h {
		switch m.Role {
		case "user":
			r.emit("user_message_chunk", map[string]any{
				"content": map[string]any{"type": "text", "text": m.Conteudo},
			})
		case "assistant":
			if m.Conteudo != "" {
				r.Resposta(m.Conteudo)
			}
		case "tool_call":
			id := a.nextID()
			ids[m.ToolID] = id
			upd := map[string]any{
				"toolCallId": id,
				"title":      m.ToolName,
				"kind":       "other",
				"status":     "pending",
			}
			if m.ToolArgs != "" {
				upd["rawInput"] = rawInput(m.ToolArgs)
			}
			r.emit("tool_call", upd)
		case "tool_result":
			id := ids[m.ToolID]
			if id == "" {
				continue
			}
			status := "completed"
			if m.IsErro {
				status = "failed"
			}
			upd := map[string]any{"toolCallId": id, "status": status}
			if echo := shortEcho(m.Conteudo); echo != "" {
				upd["content"] = toolContent(echo)
			}
			r.emit("tool_call_update", upd)
		}
	}
}

// toolContent is the ACP shape of a tool call's output: a list of
// ToolCallContent, each wrapping a content block.
func toolContent(text string) []map[string]any {
	return []map[string]any{{"type": "content", "content": map[string]any{"type": "text", "text": text}}}
}

// shortEcho truncates replayed output: the client is redrawing history, it
// does not need 60 KiB of grep from three turns ago.
func shortEcho(s string) string {
	const limit = 2 << 10
	if len(s) > limit {
		return s[:limit] + "…"
	}
	return s
}

// ── session/prompt ─────────────────────────────────────────────────────────

func (a *Agente) prompt(ctx context.Context, w io.Writer, req Request) error {
	var p struct {
		SessionID string        `json:"sessionId"`
		Prompt    []promptBlock `json:"prompt"`
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return WriteError(w, req.ID, CodParams, "invalid params: "+err.Error())
		}
	}
	if p.SessionID == "" || len(p.Prompt) == 0 {
		return WriteError(w, req.ID, CodParams, "invalid params: sessionId and prompt (at least one block) are required")
	}
	s, ok := a.lookupSession(p.SessionID)
	if !ok {
		return WriteError(w, req.ID, CodErroAgente, "unknown session: "+p.SessionID)
	}

	promptText, ignored := joinPrompt(p.Prompt)
	if ignored > 0 {
		a.logf("acp: session %s: %d prompt block(s) of an unsupported type ignored", p.SessionID, ignored)
	}
	if promptText == "" {
		return WriteError(w, req.ID, CodParams, "invalid params: prompt has no text block")
	}

	q := &queuedPrompt{ctx: ctx, w: w, reqID: req.ID, text: promptText}
	a.mu.Lock()
	if a.shutting {
		a.mu.Unlock()
		return nil
	}
	if s.closed {
		a.mu.Unlock()
		return WriteError(w, req.ID, CodErroAgente, "unknown session: "+p.SessionID)
	}
	// Busy = a client turn is running or the agent started one on its own
	// (sub-agent notice). The prompt then waits in the session queue (FIFO)
	// and its response comes when it has run. A non-empty queue on an idle
	// session is the instant between a self-started turn ending and
	// startAfterAuto: joining the queue keeps FIFO.
	if s.cancel != nil || s.autoIdle != nil || len(s.queue) > 0 {
		pos, ok := a.enqueueLocked(s, q)
		if ok {
			// Under a.mu: the prompt cannot leave the queue before stopWait is set.
			q.stopWait = a.waitKeepalive(s, q)
		}
		a.mu.Unlock()
		if !ok {
			return WriteError(w, req.ID, CodTurnoRodando, "prompt queue of this session is full")
		}
		a.announceQueued(s, w, req.ID, pos)
		return nil
	}
	// The turn ctx dies on session/cancel OR on the Handle ctx, whichever
	// comes first.
	st := a.claimLocked(s, q)
	a.running.Add(1)
	a.mu.Unlock()
	go a.runTurn(s, st)
	return nil
}

// keepalive emits a periodic notification while a turn runs. A long turn (a
// provider round can take minutes) would otherwise leave the wire silent, and
// the connector gives up on 10 minutes of silence — the session/prompt never
// got an answer even though the turn was still alive. The returned stop() ends
// the ticker.
func (a *Agente) keepalive(rend *acpRenderer, ctx context.Context) func() {
	t := time.NewTicker(keepaliveInterval)
	done := make(chan struct{})
	exited := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(exited)
		for {
			select {
			case <-t.C:
				rend.Pensando()
			case <-done:
				t.Stop()
				return
			case <-ctx.Done():
				t.Stop()
				return
			}
		}
	}()
	// Waits for the goroutine: no keepalive may follow the end of the turn.
	return func() { once.Do(func() { close(done); <-exited }) }
}

// errorMessage swaps Go's terse "context canceled" for a sentence the ACP
// client understands: it was the client who cancelled.
func errorMessage(err error) string {
	if errors.Is(err, context.Canceled) {
		return "turn cancelled by the client (session/cancel)"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "turn expired (deadline exceeded)"
	}
	return err.Error()
}

// ── session/cancel ─────────────────────────────────────────────────────────

func (a *Agente) cancel(w io.Writer, req Request) error {
	var p struct {
		SessionID string         `json:"sessionId"`
		Meta      map[string]any `json:"_meta"`
	}
	// A notification never gets a response, not even an error.
	fail := func(code int, msg string) error {
		if !req.TemID() {
			a.logf("acp: session/cancel ignored: %s", msg)
			return nil
		}
		return WriteError(w, req.ID, code, msg)
	}
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail(CodParams, "invalid params: "+err.Error())
		}
	}
	if p.SessionID == "" {
		return fail(CodParams, "invalid params: sessionId is required")
	}
	s, ok := a.lookupSession(p.SessionID)
	if !ok {
		return fail(CodErroAgente, "unknown session: "+p.SessionID)
	}
	// The queue survives the cancellation of a client turn, not that of a
	// self-started one (prompt_queue.go). The client asks to drop it with _meta.
	clear, _ := p.Meta[ClearQueueMeta].(bool)
	a.mu.Lock()
	c := s.cancel
	auto := s.autoCancel
	var dropped []*queuedPrompt
	if clear || c == nil {
		dropped = s.queue
		s.queue = nil
	}
	if s.autoIdle != nil {
		s.cancelled = append(s.cancelled, dropped...)
		dropped = nil
	}
	// Cancelled under the lock: a self-started turn cannot end in between and
	// hand the session over unnoticed.
	if auto != nil {
		auto()
	}
	if c != nil {
		c()
	}
	a.mu.Unlock()
	a.discard(dropped, "cancelled by session/cancel")
	if c != nil || auto != nil {
		a.logf("acp: cancellation requested for session %s", s.id)
	} else {
		a.logf("acp: cancellation with no in-flight turn in session %s", s.id)
	}
	if !req.TemID() {
		return nil
	}
	return a.respond(w, NovaResposta(req.ID, map[string]any{}))
}

// lookupSession finds an existing session.
func (a *Agente) lookupSession(id string) (*session, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[id]
	return s, ok
}

// respond writes a response, serialized with all other writes.
func (a *Agente) respond(w io.Writer, r Response) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return EscreverLinha(w, r)
}

// notify writes a one-way notification (session/update).
func (a *Agente) notify(w io.Writer, n Notification) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	return EscreverLinha(w, n)
}

// nextID yields process-unique tool call ids (clients index by them).
func (a *Agente) nextID() string {
	return fmt.Sprintf("tool-%d", a.seq.Add(1))
}

// Esperar waits for in-flight turns. It serves a host that wants to shut down
// cleanly: Sirve calls it before closing the descriptors, so no response is
// left half-written. Turns stuck on network I/O only exit with a cancelled ctx.
func (a *Agente) Esperar() { a.running.Wait() }

// ── acpRenderer ────────────────────────────────────────────────────────────

// acpRenderer translates the runtime's Renderer into ACP notifications.
// Translation rule, chosen so the client loses no information without
// inventing events the protocol does not have:
//
//	Resposta     → agent_message_chunk (the model's text; runtime delivers it whole)
//	Nota         → agent_message_chunk (text of a round that also calls tools)
//	Pensou       → agent_thought_chunk (provider-exposed reasoning; the client persists it with Thinking)
//	ToolComecou  → tool_call in_progress, kind "other", arguments as rawInput
//	ToolTerminou → tool_call_update with the final status and an output excerpt
//	Tool / Eco   → fallback when the runtime does not use the live path
//	Guardrail    → compaction_update, or the opencode/compaction marker on
//	               session_info_update when the client lacks the capability
//	Tokens       → nothing: the usage footer is a local UI matter, not protocol
type acpRenderer struct {
	a       *Agente
	w       io.Writer
	session string
	childID string
	// parentID/depth place a nested child in the tree (see AvisarAtividadeSubagenteDe).
	parentID string
	depth    int

	mu   sync.Mutex
	last string // toolCallId of the last tool_call, for Eco to attach to
	// ids maps the runtime's live id ("3/c1") to the toolCallId given to the
	// client, so ToolSaida/ToolTerminou hit the call that was announced.
	ids map[string]string
}

func (r *acpRenderer) Resposta(text string) {
	// The chunk content is a single-block OBJECT ({type,text}), not two loose
	// fields on the update: that is the format the ACP client validates.
	r.emitTagged("assistant", "agent_message_chunk", map[string]any{
		"content": map[string]any{"type": "text", "text": text},
	})
}

func (r *acpRenderer) Tool(name string, dur time.Duration, failed bool) {
	status := "completed"
	if failed {
		status = "failed"
	}
	id := r.a.nextID()
	r.mu.Lock()
	r.last = id
	r.mu.Unlock()
	r.emitTagged("tool_call", "tool_call", map[string]any{
		"toolCallId": id,
		"title":      name,
		"kind":       "other",
		"status":     status,
	})
}

// Nota is the text of a round that also called tools ("let me check X"). It
// goes out as agent_message_chunk: a client that sees a tool_call after text
// knows that text was an intermediate message, not the answer.
func (r *acpRenderer) Nota(text string) {
	r.emitTagged("note", "agent_message_chunk", map[string]any{
		"content": map[string]any{"type": "text", "text": text},
	})
}

// Pensou carries provider-exposed reasoning through ACP. The Agents connector
// appends agent_thought_chunk to the active Thinking row and persists its detail
// when that row closes, so it remains clickable after the turn. This is distinct
// from Pensando's empty keepalive/session-state update.
func (r *acpRenderer) Pensou(text string, _ time.Duration) {
	r.emitTagged("thinking", "agent_thought_chunk", map[string]any{
		"content": map[string]any{"type": "text", "text": text},
	})
}

// ToolComecou announces the call BEFORE it runs, with its arguments as
// rawInput, so the client can show "grep: pattern in file" instead of "grep".
func (r *acpRenderer) ToolComecou(id, name, args string) {
	toolCallID := r.a.nextID()
	r.mu.Lock()
	if r.ids == nil {
		r.ids = make(map[string]string)
	}
	r.ids[id] = toolCallID
	r.last = toolCallID
	r.mu.Unlock()
	r.emitTagged("tool_call", "tool_call", map[string]any{
		"toolCallId": toolCallID,
		"title":      name,
		"kind":       "other",
		"status":     "in_progress",
		"rawInput":   rawInput(args),
	})
}

// rawInput turns the call's JSON arguments into ACP rawInput. Arguments that
// are not valid JSON (a truncated call) go as the raw string: still readable.
func rawInput(args string) any {
	var v any
	if err := json.Unmarshal([]byte(args), &v); err != nil {
		return args
	}
	return v
}

// ToolSaida is silent: ACP content in a tool_call_update REPLACES the previous
// content, so streaming chunks would show only the last one and every chunk
// would be one more event for the client. The result arrives in ToolTerminou.
func (r *acpRenderer) ToolSaida(string, string) {}

// ToolTerminou closes the call announced by ToolComecou with the final status
// and an excerpt of the output.
func (r *acpRenderer) ToolTerminou(id, _, _, output string, _ time.Duration, failed bool) {
	r.mu.Lock()
	toolCallID := r.ids[id]
	delete(r.ids, id)
	r.mu.Unlock()
	if toolCallID == "" {
		return
	}
	status := "completed"
	if failed {
		status = "failed"
	}
	upd := map[string]any{"toolCallId": toolCallID, "status": status}
	if echo := shortEcho(output); echo != "" {
		upd["content"] = toolContent(echo)
	}
	r.emitTagged("tool_call", "tool_call_update", upd)
}

func (r *acpRenderer) Eco(output string) {
	if output == "" {
		return
	}
	r.mu.Lock()
	id := r.last
	r.mu.Unlock()
	if id == "" {
		return // stray echo, no tool call to attach to
	}
	r.emit("tool_call_update", map[string]any{
		"toolCallId": id,
		"content":    toolContent(output),
	})
}

// Guardrail reports a compaction as session STATE, never as conversation
// content. As an agent_message_chunk it reached the client as the model's own
// words: one "[guardrail] …" bubble per prune, a dozen in five minutes on a long
// turn, and the chat read as an agent that was doing nothing (2026-10-22).
//
// ACP has a dedicated update for this, gated by the client's capability:
//   - client advertised session.compaction → compaction_update with a terminal
//     status (the guardrail prune is instant, and "one completed update is
//     enough" per the spec);
//   - otherwise the spec forbids compaction_update, and this follows OpenCode's
//     fallback: session_info_update carrying _meta["opencode/compaction"]. A
//     client that does not know the marker ignores it, which is the point.
func (r *acpRenderer) Guardrail(proactive bool) {
	id := fmt.Sprintf("cmp-%d", r.a.seq.Add(1))
	if r.a.compaction.Load() {
		r.emit("compaction_update", map[string]any{
			"compactionId": id,
			"status":       "completed",
		})
		return
	}
	reason := "auto"
	if !proactive {
		// The provider rejected the request size; still automatic, but the
		// detail is worth keeping for whoever reads the marker.
		reason = "overflow"
	}
	r.emit("session_info_update", map[string]any{
		"_meta": map[string]any{
			"opencode/compaction": map[string]any{
				"status":    "completed",
				"messageId": id,
				"reason":    reason,
			},
		},
	})
}

// Retentando tells the client the dealer is repeating a failed request. It is
// session STATE, never conversation content: as an agent_thought_chunk it
// landed in the client's "Raciocínio" panel, glued to the keepalives, and read
// as the model leaking garbage as reasoning (2026-10-23, conversation 93825).
// It goes out as session_info_update with a _meta marker (same fallback as the
// guardrail): a client that does not know the marker ignores it.
func (r *acpRenderer) ProtocoloAlternativo(from, to string) {
	text := fmt.Sprintf("[protocol] %s endpoint unavailable; using %s", from, to)
	r.emit("session_info_update", map[string]any{
		"_meta": map[string]any{
			"barroso/protocolFallback": map[string]any{"from": from, "to": to},
		},
	})
	r.a.logf("acp: session %s: %s", r.session, text)
}

func (r *acpRenderer) Retentando(attempt, max int, wait time.Duration, reason error) {
	text := fmt.Sprintf("[retry] provider failed (%v); attempt %d/%d in %s", reason, attempt, max, wait.Round(time.Second))
	r.emit("session_info_update", map[string]any{
		"_meta": map[string]any{
			"barroso/retry": map[string]any{
				"attempt": attempt,
				"max":     max,
				"waitMs":  wait.Milliseconds(),
				"reason":  fmt.Sprint(reason),
			},
		},
	})
	r.a.logf("acp: session %s: %s", r.session, text)
}

// Fases reports how the wall time of the round that just ended split between
// the harness (prepMs, before the request left), the model (modelMs) and the
// previous cycle's tools (toolsMs). It is a _meta marker, not text: a client
// that does not know it ignores it, and "thinking" stays the model's time
// only. Without it a panel draws one row from the end of a tool to the end
// of the answer, and a busy machine reads as a slow model (Zoe, 13/11).
func (r *acpRenderer) Fases(prep, model, tools time.Duration) {
	r.emit("session_info_update", map[string]any{
		"_meta": map[string]any{
			"barroso/phases": map[string]any{
				"prepMs":  prep.Milliseconds(),
				"modelMs": model.Milliseconds(),
				"toolsMs": tools.Milliseconds(),
			},
		},
	})
}

// KeepaliveInterval is how often a running turn speaks on the wire. A variable,
// not a constant, so tests can shrink it.
var keepaliveInterval = 20 * time.Second

// Pensando is the keepalive notification: it only exists so the wire is not
// silent. It must carry NO text — as an agent_thought_chunk every tick
// appended "[keepalive] turn still running" to the client's reasoning panel
// (2026-10-23). A session_info_update with a _meta marker keeps the connection
// alive and is ignored by clients that do not know the marker.
func (r *acpRenderer) Pensando() {
	r.emit("session_info_update", map[string]any{
		"_meta": map[string]any{
			"barroso/keepalive": map[string]any{"status": "running"},
		},
	})
}

// Entregue is runtime.RendererSteer: text that joined the conversation in the
// middle of the turn (a sub-agent notice). The client gets the same
// user_message_chunk it gets for a notice turn the agent starts on its own.
func (r *acpRenderer) Entregue(text string) {
	r.emit("user_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": text}})
}

// Tokens is deliberately silent: see the type comment.
func (r *acpRenderer) Tokens(int, int, time.Duration, bool) {}

// emit sends a session/update. A write failure is only logged: the Handle loop
// owns the wire, and a tool cannot abort the turn because the client closed
// its read side — the turn is over, the response will fail on its own.
func (r *acpRenderer) emit(sessionUpdate string, update map[string]any) {
	r.emitTagged(sessionUpdate, sessionUpdate, update)
}

func (r *acpRenderer) emitTagged(activityKind, sessionUpdate string, update map[string]any) {
	update["sessionUpdate"] = sessionUpdate
	if r.childID != "" {
		meta, _ := update["_meta"].(map[string]any)
		if meta == nil {
			meta = make(map[string]any)
			update["_meta"] = meta
		}
		info := map[string]any{"taskId": r.childID, "kind": activityKind}
		if r.parentID != "" {
			info["parentTaskId"] = r.parentID
		}
		if r.depth > 0 {
			info["depth"] = r.depth
		}
		meta[SubagentActivityMeta] = info
	}
	n := NovaNotificacao("session/update", map[string]any{
		"sessionId": r.session,
		"update":    update,
	})
	// Missing fields must be omitted, not null: the ACP client validates the
	// update format.
	if err := r.a.notify(r.w, n); err != nil {
		r.a.logf("acp: failed to emit %s: %v", sessionUpdate, err)
	}
}
