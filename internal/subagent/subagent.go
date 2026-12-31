// Package subagent implements the sibling-task runner: autonomous sub-agents
// that run in the background with ALL built-in tools EXCEPT delegation, and an
// in-memory task registry exposed to the parent agent through three tools
// (spawn/status/result).
//
// The "child does not delegate" invariant holds BY CONSTRUCTION, not by
// filtering: runtime.Session.Send builds each turn's tool list by calling
// tools.SpecsBuiltins() (session.go: `lista := tools.SpecsBuiltins()`), and
// this package's specs are handed ONLY to the parent's list by the caller's
// wiring. No code path injects <prefix>_spawn into a child session — the
// sub-agent is born without it —, and the task prompt is passed to the child
// AS IS, with no wrapper: whoever wants extra instructions writes them in the
// prompt.
//
// Persistence is OUT OF SCOPE: the registry lives only in memory and tasks die
// with the process. The sessions slice plugs in the store later; Tarefa
// already carries a deterministic ID and an explicit lifecycle, which is all a
// persisted registry needs.
//
// LIFETIME: Spawn derives the child session's context from the given ctx
// (context.WithCancel), so cancelling the parent cancels the task. The REPL
// creates a ctx PER TURN and cancels it at the end of the line — passing that
// ctx would bury the task as soon as the turn ended. For tasks that outlive
// the turn, the wiring must use a long-lived ctx (e.g.
// g.Vincular(context.Background()) once, and Spawn with a ctx at that level);
// Cancelar remains the per-task stop. See Vincular.
package subagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/runtime"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

const (
	// PrefixoPadrao is the launcher tool's name (and the status/result
	// prefix) when Config.Nome is empty: subagent / subagent_status /
	// subagent_result. Single lowercase tool name, opencode-style.
	PrefixoPadrao = "subagent"

	// TetoTranscript caps the number of tool-trace lines per task.
	TetoTranscript = 200
	// TetoConversa caps the number of activity entries kept per task.
	TetoConversa = 300
	// TetoTextoConversa bounds each captured activity body.
	TetoTextoConversa = 16 << 10
)

const (
	EventoPensamento = "thinking"
	EventoNota       = "note"
	EventoResposta   = "assistant"
	EventoToolCall   = "tool_call"
	EventoSistema    = "system"
	EventoUsuario    = "user"
)

// Evento is one visible part of a sub-agent's conversation. Tool calls and
// results are separate, so the UI can show a call while its tool is still
// running, then update it when the result arrives.
type Evento struct {
	ID         string
	Tipo       string
	Nome       string
	Args       string
	Texto      string
	Duracao    time.Duration
	Erro       bool
	Executando bool
}

// Task states.
const (
	Queued    = "queued"
	Running   = "running"
	Completed = "completed"
	Failed    = "failed"
	Cancelled = "cancelled"
)

// Config is the manager's configuration. Nome is the launcher tool's name
// exposed to the parent ("subagent"; status/result get it as a prefix:
// subagent_status/subagent_result). There
// is no concurrency or count cap: every task starts running on Spawn.
type Config struct {
	Nome string
}

// Tarefa is a sibling task: what was requested, what state it is in and what
// the sub-agent produced. Resultado is the child's FINAL text (what
// <prefix>_result returns); Erro is ONE failure line; the tool trace lives in
// transcript (capped at TetoTranscript lines).
//
// The lifecycle fields are written by the worker and read by anyone, always
// under Gerente.mu — the task has NO lock of its own, which is why it can be
// copied (snapshot, tests) without tripping vet.
type Tarefa struct {
	ID          string
	Prompt      string
	Estado      string
	Criada      time.Time
	Inicada     time.Time
	TerminadaEm time.Time
	Resultado   string
	Erro        string
	Modelo      string // model the task runs with (the parent's unless the launch asked for another)
	Dono        string // id of the task that launched this one ("" = the root session)
	Prof        int    // depth in the tree: 1 = child of the root, 2 = grandchild (the last level)
	Aguardando  bool   // running, but only waiting for its own sub-agents to finish

	cfg  config.Config // configuration this task runs with; its own sub-agents inherit it
	wake chan struct{} // buffered(1): a sub-agent finished or a message arrived while waiting

	gen   int       // run generation: a resumed task (Mensagem) starts a new one
	sinal time.Time // last sign of life from the child (any event); see watch
	stall string    // set by watch when the child went silent for StallLimite

	cancel     context.CancelFunc
	ctx        context.Context // child session; born together with the (ctx, cancel) pair
	sess       *runtime.Session
	transcript []string
	conversa   []Evento
}

// Transcricao returns a copy of the tool trace (observability/tests).
func (t *Tarefa) Transcricao() []string {
	return append([]string(nil), t.transcript...)
}

// Conversa returns a copy of the captured conversation activity.
func (t *Tarefa) Conversa() []Evento {
	return append([]Evento(nil), t.conversa...)
}

// collector is a sub-agent's runtime.Renderer: it draws nothing, it only
// COLLECTS output into the Tarefa. Resposta accumulates the final text in
// Resultado; Tool records a trace line; Eco/Guardrail/Tokens are no-ops —
// whoever only wants the result needs neither echo nor a token footer.
//
// It holds the manager lock only to write into the task (never across the
// network call), and it is the ONLY writer of Resultado/transcript while the
// task runs.
type collector struct {
	g *Gerente
	t *Tarefa
}

// activity stores one child event and calls the host outside the manager lock.
// The callback may write to the ACP stream and must not run while g.mu is held.
func (c *collector) activity(event Evento, result bool) {
	c.g.mu.Lock()
	c.t.sinal = time.Now()
	if result {
		c.t.appendResult(event.Texto)
	}
	c.t.appendConversa(event)
	fn, taskID := c.g.onActivity, c.t.ID
	c.g.mu.Unlock()
	if fn != nil {
		fn(taskID, event)
	}
}

func (c *collector) Resposta(text string) {
	if text == "" {
		return
	}
	c.activity(Evento{Tipo: EventoResposta, Texto: text}, true)
}

func (c *collector) Tool(name string, _ time.Duration, isErr bool) {
	line := "[tool " + name + "]"
	if isErr {
		line = "[tool " + name + " error]"
	}
	c.g.mu.Lock()
	defer c.g.mu.Unlock()
	c.t.sinal = time.Now()
	c.t.appendTranscript(line)
}

// touch records a sign of life without storing an event (watch uses it).
func (c *collector) touch() {
	c.g.mu.Lock()
	c.t.sinal = time.Now()
	c.g.mu.Unlock()
}

// Optional renderer callbacks retain the same milestones and tool payloads
// the parent's full-screen transcript displays.
func (c *collector) Pensando()    { c.touch() }
func (c *collector) Contexto(int) { c.touch() }
func (c *collector) Pensou(text string, dur time.Duration) {
	if strings.TrimSpace(text) == "" {
		return
	}
	c.activity(Evento{Tipo: EventoPensamento, Texto: text, Duracao: dur}, false)
}
func (c *collector) Nota(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	c.activity(Evento{Tipo: EventoNota, Texto: text}, false)
}
func (c *collector) ToolComecou(id, name, args string) {
	c.activity(Evento{ID: id, Tipo: EventoToolCall, Nome: name, Args: args, Executando: true}, false)
}
func (c *collector) ToolSaida(id, chunk string) {
	if chunk == "" {
		return
	}
	c.g.mu.Lock()
	defer c.g.mu.Unlock()
	c.t.sinal = time.Now()
	for i := len(c.t.conversa) - 1; i >= 0; i-- {
		if c.t.conversa[i].ID == id && c.t.conversa[i].Tipo == EventoToolCall {
			c.t.conversa[i].Texto = limitConversationText(c.t.conversa[i].Texto + chunk)
			return
		}
	}
}
func (c *collector) ToolTerminou(id, name, args, output string, dur time.Duration, failed bool) {
	c.g.mu.Lock()
	c.t.sinal = time.Now()
	line := "[tool " + name + "]"
	if failed {
		line = "[tool " + name + " error]"
	}
	c.t.appendTranscript(line)
	event := Evento{ID: id, Tipo: EventoToolCall, Nome: name, Args: args, Texto: limitConversationText(output), Duracao: dur, Erro: failed}
	for i := len(c.t.conversa) - 1; i >= 0; i-- {
		e := &c.t.conversa[i]
		if e.ID == id && e.Tipo == EventoToolCall {
			e.Nome, e.Args, e.Texto = name, args, limitConversationText(output)
			e.Duracao, e.Erro, e.Executando = dur, failed, false
			event = *e
			break
		}
	}
	fn, taskID := c.g.onActivity, c.t.ID
	c.g.mu.Unlock()
	if fn != nil && event.ID != "" {
		fn(taskID, event)
	}
}
func (c *collector) Guardrail(proactive bool) {
	text := "Context compacted"
	if proactive {
		text = "Context compacted proactively"
	}
	c.activity(Evento{Tipo: EventoSistema, Texto: text}, false)
}
func (c *collector) Cortada(limit int, gaveUp bool) {
	text := fmt.Sprintf("Response cut at the output limit (%d tokens)", limit)
	if gaveUp {
		text += "; stopped"
	} else {
		text += "; continuing"
	}
	c.activity(Evento{Tipo: EventoSistema, Texto: text}, false)
}

func (c *collector) Eco(string) {}
func (c *collector) Tokens(int, int, time.Duration, bool) {
	c.touch()
}

// Gerente registers and runs the sibling tasks. Thread-safe: the caller
// creates and queries tasks while the workers run in the background.
type Gerente struct {
	name string
	cwd  string

	mu      sync.Mutex
	tasks   map[string]*Tarefa
	order   []string
	seq     int
	running int

	childCfg config.Config          // config inherited by ALL tasks (provider/model/key)
	catalog  runtime.CatalogFetcher // test seam for model validation; nil = dealer.Modelos
	parent   context.Context        // long-lived context; see Vincular

	// onFinish is called (outside the lock) whenever a task completes, fails
	// or is cancelled: that is how the parent learns without polling status.
	onFinish   func()
	onActivity func(taskID string, event Evento)
	delivered  map[string]bool // tasks already delivered by Terminadas

	persist func(kind string, payload map[string]any) // lifecycle records; see persist.go
	now     func() time.Time                          // test seam; nil = time.Now

	// lastStatus is when subagent_status last gave the full report; see
	// statusSpec (anti-polling guard).
	lastStatus map[string]time.Time // per owner

	// spawnTurn is the ctx of the turn that already launched sub-agents: a
	// turn launches only once (see spawnSpec).
	spawnTurn map[string]any // per owner
}

// firstSpawnOfTurn reports whether this turn (identified by runtime.Turn, else the tool's ctx)
// has not launched sub-agents yet, and marks it as having launched.
func (g *Gerente) firstSpawnOfTurn(dono string, ctx context.Context) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	var turn any = ctx
	if t := runtime.Turn(ctx); t != nil {
		turn = t
	}
	if turn != nil && g.spawnTurn[dono] == turn {
		return false
	}
	if g.spawnTurn == nil {
		g.spawnTurn = map[string]any{}
	}
	g.spawnTurn[dono] = turn
	return true
}

// Novo creates a task manager.
func Novo(cfg Config) *Gerente {
	name := strings.TrimSpace(cfg.Nome)
	if name == "" {
		name = PrefixoPadrao
	}
	cwd, _ := os.Getwd()
	return &Gerente{
		name:      name,
		cwd:       cwd,
		tasks:     map[string]*Tarefa{},
		delivered: map[string]bool{},
		parent:    context.Background(),
	}
}

// AoTerminar registers who is notified when a task finishes (completed,
// failed or cancelled). The notification does not carry the task: the
// receiver calls Terminadas, which delivers each finished task only once —
// several tasks finishing together become a single notice to the parent.
func (g *Gerente) AoTerminar(fn func()) {
	g.mu.Lock()
	g.onFinish = fn
	g.mu.Unlock()
}

// AoAtividade registers a host for each visible child event. Callbacks run
// outside the manager lock so the host can safely write to a protocol stream.
func (g *Gerente) AoAtividade(fn func(taskID string, event Evento)) {
	g.mu.Lock()
	g.onActivity = fn
	g.mu.Unlock()
}

// Terminadas returns copies of the tasks that finished and were not yet
// delivered to the parent, in creation order, and marks them as delivered.
func (g *Gerente) Terminadas() []Tarefa { return g.terminadasDe("") }

// terminadasDe is Terminadas for the sub-agents launched by task dono ("" = the
// root session). Each level only receives its own direct children.
func (g *Gerente) terminadasDe(dono string) []Tarefa {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.terminadasLocked(dono)
}

// terminadasLocked is terminadasDe with g.mu already held.
func (g *Gerente) terminadasLocked(dono string) []Tarefa {
	var out []Tarefa
	var ids []string
	for _, id := range g.order {
		t := g.tasks[id]
		if t == nil || t.Dono != dono || g.delivered[id] || t.TerminadaEm.IsZero() {
			continue
		}
		g.delivered[id] = true
		ids = append(ids, id)
		out = append(out, copyTask(t))
	}
	g.persistDelivered(ids)
	return out
}

// markDelivered: the parent already read the result (subagent_result), so the
// automatic notice for that task need not repeat the text.
func (g *Gerente) markDelivered(id string) {
	g.mu.Lock()
	if t := g.tasks[id]; t != nil && !t.TerminadaEm.IsZero() && !g.delivered[id] {
		g.delivered[id] = true
		g.persistDelivered([]string{id})
	}
	g.mu.Unlock()
}

// Ativas counts the tasks that have not finished yet.
//
// Only the root session's own sub-agents count: a child that still waits for its
// grandchildren is itself unfinished, so the grandchildren add nothing.
func (g *Gerente) Ativas() int { return g.ativasDe("") }

// ativasDe counts the unfinished sub-agents launched by task dono.
func (g *Gerente) ativasDe(dono string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ativasLocked(dono)
}

func (g *Gerente) ativasLocked(dono string) int {
	n := 0
	for _, t := range g.tasks {
		if t.Dono == dono && t.TerminadaEm.IsZero() {
			n++
		}
	}
	return n
}

// notify tells whoever launched t that it finished: the host for a task of the
// root session (onFinish), the owner task's worker for a nested one (wake).
// It runs outside the lock.
func (g *Gerente) notify(t *Tarefa) {
	g.mu.Lock()
	if t != nil && t.Dono != "" {
		if o := g.tasks[t.Dono]; o != nil && o.wake != nil {
			select {
			case o.wake <- struct{}{}:
			default:
			}
		}
		g.mu.Unlock()
		return
	}
	fn := g.onFinish
	g.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// Prefixo returns this manager's tool prefix.
func (g *Gerente) Prefixo() string { return g.name }

// Cwd returns the directory tasks run in by default.
func (g *Gerente) Cwd() string { return g.cwd }

// DefinirCwd changes the working directory of future tasks.
func (g *Gerente) DefinirCwd(cwd string) { g.mu.Lock(); g.cwd = cwd; g.mu.Unlock() }

// ConfigPai stores the configuration every child task inherits (same
// provider/model/key as the parent). Called by the wiring — normally via
// Especificacoes, which already receives the parent config.
func (g *Gerente) ConfigPai(cfg config.Config) {
	g.mu.Lock()
	g.childCfg = cfg
	g.mu.Unlock()
}

// Vincular replaces the parent context used when Spawn gets a nil ctx. The
// REPL calls it once with context.Background() so sibling tasks outlive the
// turn that created them (the per-turn ctx is cancelled at the end of the line).
func (g *Gerente) Vincular(parent context.Context) {
	if parent == nil {
		parent = context.Background()
	}
	g.mu.Lock()
	g.parent = parent
	g.mu.Unlock()
}

// Tarefas returns a snapshot of the tasks in creation order (the internal map
// never escapes).
func (g *Gerente) Tarefas() []*Tarefa {
	g.mu.Lock()
	out := make([]*Tarefa, 0, len(g.order))
	for _, id := range g.order {
		if t := g.tasks[id]; t != nil {
			out = append(out, t)
		}
	}
	g.mu.Unlock()
	return out
}

// Fotos returns COPIES of all tasks, in creation order, read under the same
// lock the workers use to write. This is what the UI should use: the Tarefas
// pointers are live, and reading Estado/Resultado from them while a worker
// writes is a data race.
func (g *Gerente) Fotos() []Tarefa {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]Tarefa, 0, len(g.order))
	for _, id := range g.order {
		t := g.tasks[id]
		if t == nil {
			continue
		}
		out = append(out, copyTask(t))
	}
	return out
}

// Origem reports who launched a task and how deep it sits (0 = unknown task).
// Cheap alternative to Fotos for hosts that tag every event with it.
func (g *Gerente) Origem(id string) (dono string, prof int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if t := g.tasks[id]; t != nil {
		return t.Dono, t.Prof
	}
	return "", 0
}

// snapshot returns a consistent copy of a task (the whole read happens under
// the same lock the workers use to write).
func (g *Gerente) snapshot(id string) (Tarefa, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	t, ok := g.tasks[id]
	if !ok || t == nil {
		return Tarefa{}, false
	}
	return copyTask(t), true
}

func copyTask(t *Tarefa) Tarefa {
	cp := *t
	cp.transcript = append([]string(nil), t.transcript...)
	cp.conversa = append([]Evento(nil), t.conversa...)
	cp.cancel, cp.ctx, cp.sess, cp.wake = nil, nil, nil, nil
	return cp
}

// finish closes a task's lifecycle (called under the manager lock). An empty
// errText gets a default text per state, so that <prefix>_result never
// returns a state without explanation.
func (t *Tarefa) finish(state, errText string) {
	t.Estado = state
	if errText == "" {
		switch state {
		case Cancelled:
			errText = "cancelled"
		}
	}
	if errText != "" {
		t.Erro = errText
	}
	t.TerminadaEm = time.Now()
	t.Aguardando = false
	t.cancel = nil
	t.ctx = nil
}

// markStarted records that the task left the queue and started running.
func (t *Tarefa) markStarted() {
	t.Estado = Running
	t.Inicada = time.Now()
	t.sinal = t.Inicada
	t.stall = ""
}

// appendResult adds the model's text to the final result.
func (t *Tarefa) appendResult(text string) {
	if t.Resultado != "" {
		t.Resultado += "\n"
	}
	t.Resultado += text
}

// appendTranscript records an executed tool, honouring the line cap.
func (t *Tarefa) appendTranscript(line string) {
	if len(t.transcript) >= TetoTranscript {
		return
	}
	t.transcript = append(t.transcript, line)
}

func (t *Tarefa) appendConversa(event Evento) {
	if len(t.conversa) >= TetoConversa {
		return
	}
	event.Nome = limitConversationText(event.Nome)
	event.Args = limitConversationText(event.Args)
	event.Texto = limitConversationText(event.Texto)
	t.conversa = append(t.conversa, event)
}

func limitConversationText(text string) string {
	if len(text) <= TetoTextoConversa {
		return text
	}
	text = text[:TetoTextoConversa]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text + "… (truncated)"
}

// Spawn creates a task and hands it to the runner. The prompt goes to the
// child AS IS. The given ctx (or the bound one, if nil) produces the child
// session's context: cancelling it cancels the task. There is no cap: the task
// starts running right away and Spawn never blocks. Returns the deterministic
// id (t1, t2, …).
func (g *Gerente) Spawn(ctx context.Context, request string) (string, error) {
	return g.spawn(ctx, request, nil)
}

// ConfigFilha returns the configuration tasks inherit (the parent's).
func (g *Gerente) ConfigFilha() config.Config {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.childCfg
}

// ResolverModelo returns the inherited configuration switched to model id (same
// provider), validated against the provider's catalog. An empty id is the
// parent's own model. Call it BEFORE SpawnCom so a bad id fails the launch
// instead of a task.
func (g *Gerente) ResolverModelo(ctx context.Context, id string) (config.Config, error) {
	g.mu.Lock()
	fetch := g.catalog
	g.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	return runtime.ResolveModel(ctx, g.ConfigFilha(), id, fetch)
}

// configDe is the configuration the sub-agents launched by task dono inherit:
// the root's for "", otherwise the one the owner task itself runs with (so a
// grandchild gets the child's model, not the root's).
func (g *Gerente) configDe(dono string) config.Config {
	if dono == "" {
		return g.ConfigFilha()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if t := g.tasks[dono]; t != nil {
		return t.cfg
	}
	return g.childCfg
}

// resolverModeloDe is ResolverModelo against the owner's configuration.
func (g *Gerente) resolverModeloDe(ctx context.Context, dono, id string) (config.Config, error) {
	g.mu.Lock()
	fetch := g.catalog
	g.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	return runtime.ResolveModel(ctx, g.configDe(dono), id, fetch)
}

// SpawnCom is Spawn with an explicit configuration for this one task (see
// ResolverModelo): the sub-agent runs on another model of the same provider.
func (g *Gerente) SpawnCom(ctx context.Context, request string, cfg config.Config) (string, error) {
	return g.spawn(ctx, request, &cfg)
}

func (g *Gerente) spawn(ctx context.Context, request string, override *config.Config) (string, error) {
	return g.spawnDe("", ctx, request, override)
}

// spawnDe launches a sub-agent on behalf of task dono ("" = the root session).
// The tree has at most runtime.ProfundidadeMaxima levels: the manager refuses a
// launch below that, whatever the model was told. A nested task lives in its
// owner's context (cancelling the owner cancels it) and inherits the owner's
// configuration.
func (g *Gerente) spawnDe(dono string, ctx context.Context, request string, override *config.Config) (string, error) {
	if strings.TrimSpace(request) == "" {
		return "", fmt.Errorf("empty prompt")
	}
	g.mu.Lock()
	prof := 1
	cfg := g.childCfg
	if dono != "" {
		o := g.tasks[dono]
		if o == nil {
			g.mu.Unlock()
			return "", fmt.Errorf("task %s does not exist", dono)
		}
		if o.Prof >= runtime.ProfundidadeMaxima {
			g.mu.Unlock()
			return "", fmt.Errorf("maximum sub-agent depth reached: a sub-agent at depth %d cannot launch sub-agents", o.Prof)
		}
		prof = o.Prof + 1
		cfg = o.cfg
		if ctx == nil {
			ctx = o.ctx
		}
		if ctx == nil {
			g.mu.Unlock()
			return "", fmt.Errorf("task %s is not running: it cannot launch sub-agents", dono)
		}
	}
	if ctx == nil {
		ctx = g.parent
	}
	if override != nil {
		cfg = *override
	}
	cwd := g.cwd
	g.seq++
	t := &Tarefa{ID: fmt.Sprintf("t%d", g.seq), Prompt: request, Estado: Queued, Criada: time.Now(), Modelo: cfg.Model,
		Dono: dono, Prof: prof, cfg: cfg, wake: make(chan struct{}, 1)}
	g.tasks[t.ID] = t
	g.order = append(g.order, t.ID)
	id := t.ID
	// Recorded as soon as it exists: if the process dies while it runs, the
	// log still says this task was launched (see Restaurar).
	t.Estado = Running
	g.persistTask(t, true)
	t.Estado = Queued
	g.mu.Unlock()

	if ctx.Err() != nil {
		// Parent already dead: the task is born cancelled instead of
		// pretending to run.
		g.mu.Lock()
		g.fin(t, Cancelled, "parent context was already done")
		g.mu.Unlock()
		g.notify(t)
		return id, nil
	}
	if !cfg.Pronta() {
		g.mu.Lock()
		g.fin(t, Failed, "incomplete config: "+strings.Join(cfg.Faltas(), ", "))
		g.mu.Unlock()
		g.notify(t)
		return id, nil
	}

	// The child session's (ctx, cancel) pair is born RIGHT HERE, derived from
	// the parent ctx — not inside the worker. Creating it under the SAME lock
	// that marks running closes the window in which a Cancelar would see the
	// task running with a nil cancel and refuse to cancel.
	// No concurrency cap and no queue: every task starts running now.
	g.mu.Lock()
	childCtx, cancel := context.WithCancel(ctx)
	t.ctx = childCtx
	t.cancel = cancel
	cwd = g.cwd
	t.sess = runtime.NewSession(cfg)
	t.sess.ClearHistory()
	// ONE conversation identity per task, kept across its requests and
	// retries. A session without a store sent an empty identity and the dealer
	// minted a new ses_ id per request: the provider's prefix cache and the
	// gateway's account affinity were lost on every call (cached_tokens was
	// NULL in 1770/1770 Kiro requests measured on 13/11/2026). The id is
	// unique to the task, so two sub-agents never share a cache or an affinity.
	t.sess.DefinirConversa(runtime.NovoSessaoID() + "-" + t.ID)
	// Explicit identity: the child knows it is not the root, and the last level
	// loses the delegation tool. Only levels above the maximum get the tools.
	t.sess.DefinirProfundidadeAgente(t.Prof)
	// Its own job set: the sub-agent sees only its jobs. No host is registered
	// on it, so the shell tool tells the child it cannot be woken.
	t.sess.DefinirJobs(tools.NewJobSet())
	if t.Prof < runtime.ProfundidadeMaxima {
		t.sess.Injetar(especificacoesDe(g, t.ID)...)
	}
	t.markStarted()
	t.gen++
	gen := t.gen
	g.running++
	g.mu.Unlock()
	go g.watch(t, childCtx)
	go g.run(ctx, t, cwd, gen)
	return id, nil
}

// run executes the child session: the same built-in tools as the parent,
// without the delegation ones (see the package doc), an empty transcript and
// output collected by the collector. When it finishes (or fails, or is
// cancelled) it notifies the parent (AoTerminar).
//
// The child session's (ctx, cancel) pair was already created in Spawn; here it
// is used and released.
func (g *Gerente) run(ctx context.Context, t *Tarefa, cwd string, gen int) {
	defer func() { g.workerExit(t, recover(), gen) }()

	g.mu.Lock()
	childCtx, cancel := t.ctx, t.cancel
	g.mu.Unlock()
	if childCtx == nil {
		// No child session (unexpected state): fail instead of panicking;
		// the defer above notifies the parent.
		g.mu.Lock()
		g.fin(t, Failed, "child session not initialized")
		g.mu.Unlock()
		return
	}

	// OWN TRANSCRIPT, no inheritance: NewSession already starts with an empty
	// history; ClearHistory is just an explicit reinforcement of the invariant
	// (the sub-agent does not see the parent's history, nor the parent the
	// child's).
	g.mu.Lock()
	sess := t.sess
	g.mu.Unlock()

	g.turns(ctx, t, sess, childCtx, cancel, cwd, t.Prompt)
}

// workerExit closes a worker goroutine: a panic inside the sub-agent runs in
// its own goroutine and, without recover, used to bring down the whole bh (main
// session included), so it becomes a task failure; then the slot is released
// and the parent is notified.
func (g *Gerente) workerExit(t *Tarefa, recovered any, gen int) {
	if recovered != nil {
		g.mu.Lock()
		g.fin(t, Failed, fmt.Sprintf("panic: %v", recovered))
		g.mu.Unlock()
	}
	g.mu.Lock()
	// Safety net: whatever way the worker ended, the task must not stay
	// "running" with nobody behind it, or the parent would wait forever for a
	// result that cannot come.
	// Only for THIS run: a task resumed by Mensagem already belongs to a newer
	// worker (gen differs) and must not be failed by the old one leaving.
	if t.TerminadaEm.IsZero() && t.gen == gen {
		g.fin(t, Failed, "the sub-agent worker exited without reporting a result")
	}
	if g.running > 0 {
		g.running--
	}
	g.mu.Unlock()
	g.notify(t)
}

// turns sends the prompt and then every message the user queued while the turn
// ran, until the inbox is empty. The inbox is read under g.mu, the same lock
// Mensagem takes before queuing, so a message is either seen here or starts a
// new turn: it is never left behind a finished task.
//
// Child session = tools.SpecsBuiltins() ONLY (session.go builds the list
// internally). No delegation spec reaches here: see the package doc.
func (g *Gerente) turns(ctx context.Context, t *Tarefa, sess *runtime.Session, childCtx context.Context, cancel context.CancelFunc, cwd, prompt string) {
	defer cancel()
	send := true
	for {
		var err error
		if send {
			err = sess.Send(childCtx, &collector{g: g, t: t}, cwd, prompt)
		} else if childCtx.Err() != nil {
			err = context.Canceled // woke up from the wait because the task was cancelled
		}
		send = true

		g.mu.Lock()
		switch {
		case err == nil:
			if queued := sess.TakeInbox(); len(queued) > 0 {
				texts := make([]string, len(queued))
				for i, m := range queued {
					texts[i] = m.Text
				}
				prompt = strings.Join(texts, "\n\n")
				g.mu.Unlock()
				continue
			}
			// This task's own sub-agents: their results go to it, as a new
			// turn, exactly like the root gets its children's. It does not
			// complete while any of them is still running: finishing would
			// cancel them (their context derives from this one) and the parent
			// would receive an answer that ignores their work.
			if t.Prof < runtime.ProfundidadeMaxima {
				if fs := g.terminadasLocked(t.ID); len(fs) > 0 {
					prompt = AvisoTerminadas(fs, g.ativasLocked(t.ID))
					g.mu.Unlock()
					continue
				}
				if g.ativasLocked(t.ID) > 0 {
					t.Aguardando = true
					wake := t.wake
					g.mu.Unlock()
					select {
					case <-wake:
					case <-childCtx.Done():
					}
					g.mu.Lock()
					t.Aguardando = false
					t.sinal = time.Now()
					g.mu.Unlock()
					send = false
					continue
				}
			}
			g.fin(t, Completed, "")
		case t.stall != "":
			g.fin(t, Failed, t.stall)
		case childCtx.Err() != nil || ctx.Err() != nil || errors.Is(err, context.Canceled):
			g.fin(t, Cancelled, "")
		default:
			g.fin(t, Failed, oneLine(err))
		}
		sess.TakeInbox()
		g.mu.Unlock()
		return
	}
}

// Mensagem sends a user message to a sub-agent. While the task runs, the text
// joins the conversation at the next safe boundary (steer). Once the task has
// finished, it resumes the same session with a new turn, so the sub-agent
// keeps everything it already knows. A task restored from a previous process
// has no session and refuses.
func (g *Gerente) Mensagem(id, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return fmt.Errorf("empty message")
	}
	g.mu.Lock()
	t := g.tasks[id]
	switch {
	case t == nil:
		g.mu.Unlock()
		return fmt.Errorf("task %s does not exist", id)
	case t.sess == nil:
		g.mu.Unlock()
		return fmt.Errorf("task %s has no live session (it did not start in this process)", id)
	case t.Estado == Queued:
		g.mu.Unlock()
		return fmt.Errorf("task %s has not started yet", id)
	}
	event := Evento{Tipo: EventoUsuario, Texto: text}
	fn := g.onActivity
	if t.Estado == Running {
		t.sess.AddSteer(runtime.Steer{Text: text})
		if t.wake != nil {
			select { // a task waiting for its sub-agents wakes up to read it
			case t.wake <- struct{}{}:
			default:
			}
		}
		t.appendConversa(event)
		g.mu.Unlock()
		if fn != nil {
			fn(id, event)
		}
		return nil
	}

	parent, cwd, sess := g.parent, g.cwd, t.sess
	if parent.Err() != nil {
		g.mu.Unlock()
		return fmt.Errorf("the session is closing; task %s cannot resume", id)
	}
	childCtx, cancel := context.WithCancel(parent)
	t.ctx, t.cancel = childCtx, cancel
	t.Estado, t.Erro, t.Resultado, t.TerminadaEm = Running, "", "", time.Time{}
	t.sinal, t.stall = time.Now(), ""
	t.gen++
	gen := t.gen
	// The resumed turn produces a NEW result: reopen delivery, otherwise
	// Terminadas would skip the task (delivered from the first turn) and the
	// parent would never receive the second answer.
	delete(g.delivered, id)
	t.appendConversa(event)
	g.persistTask(t, false)
	g.running++
	g.mu.Unlock()
	if fn != nil {
		fn(id, event)
	}
	go g.watch(t, childCtx)
	go func() {
		defer func() { g.workerExit(t, recover(), gen) }()
		g.turns(parent, t, sess, childCtx, cancel, cwd, text)
	}()
	return nil
}

// Cancelar stops a task. Queued becomes cancelled immediately; running gets
// its session's cancel() called and the worker marks it cancelled. Returns
// true only when there was something to cancel.
func (g *Gerente) Cancelar(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	t := g.tasks[id]
	if t == nil {
		return false
	}
	switch t.Estado {
	case Queued:
		g.fin(t, Cancelled, "cancelled before starting")
		go g.notify(t)
		return true
	case Running:
		if t.cancel != nil {
			t.cancel() // the worker writes cancelled while unwinding the cancel
			return true
		}
		return false
	default:
		return false
	}
}

// Stall detection. A sub-agent that is neither working nor failing (a provider
// connection that never answers, a tool stuck on a descendant holding a pipe)
// would stay "running" forever and the parent would wait for it forever. The
// dealer and the shell tool have their own idle limits (300 s each); this is
// the last line: a child that produced NO sign of life (event, tool output,
// token, thinking tick) for StallLimite is cancelled and reported as failed.
// Variables, not constants, so tests can shrink them.
var (
	StallLimite   = 30 * time.Minute
	stallInterval = 30 * time.Second
)

// watch cancels the task when it goes silent for StallLimite. It ends with the
// child context.
func (g *Gerente) watch(t *Tarefa, childCtx context.Context) {
	g.mu.Lock()
	limit, every := StallLimite, stallInterval
	g.mu.Unlock()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-childCtx.Done():
			return
		case <-tick.C:
		}
		g.mu.Lock()
		if t.Estado != Running || t.cancel == nil {
			g.mu.Unlock()
			return
		}
		if t.Aguardando {
			// Waiting for its own sub-agents is not silence: each of them has
			// its own stall watch.
			g.mu.Unlock()
			continue
		}
		if silent := time.Since(t.sinal); silent > limit {
			t.stall = fmt.Sprintf("stalled: no activity for %s; the sub-agent was stopped and produced no final result", silent.Round(time.Second))
			cancel := t.cancel
			g.mu.Unlock()
			cancel()
			return
		}
		g.mu.Unlock()
	}
}

// oneLine collapses an error into ONE short line (the Erro field is meant for
// quick reading and goes straight to the <prefix>_result tool).
func oneLine(err error) string {
	if err == nil {
		return ""
	}
	s := strings.Join(strings.Fields(err.Error()), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
