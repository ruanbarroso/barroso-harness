// Specs (tools) that the subagent package exposes to an agent that may delegate: the
// root session and the sub-agents of the first level (see spawnDe). The last level
// never receives them: neither the specs are injected nor does the runtime offer
// the tool at that depth.
package subagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// TetoResultado caps the text returned by <prefix>_result: 16 KiB. A
// sub-agent may produce a lot; the tool truncates with a marker and the parent
// asks for the rest some other way (or refines the request).
const TetoResultado = 16 << 10

// Especificacoes returns the model's delegation tools: the launcher
// <prefix> {prompts[]}, which launches the sub-agents and returns immediately,
// and <prefix>_status, a non-blocking snapshot so the parent can answer "how
// are they doing?". There is no <prefix>_result: each sub-agent's result
// arrives on its own (AvisoTerminadas). With a result tool at hand the model
// kept polling in a loop, so status is rate-limited (see statusSpec) and tells
// the model to end its turn instead. resultSpec remains for the lifecycle tests.
//
// parentCfg is the parent's configuration, inherited by the tasks (same
// provider, model and key). Spawn does not get a long-lived ctx: the tool
// caller passes the turn ctx and, for tasks that must outlive it, the wiring
// calls Vincular (see subagent.go) with a long-lived context, and then a nil
// ctx inherits that one.
func Especificacoes(g *Gerente, parentCfg config.Config) []tools.Spec {
	if g == nil {
		return nil
	}
	g.ConfigPai(parentCfg)
	return especificacoesDe(g, "")
}

// especificacoesDe is the tool set of the agent that owns the tasks dono ("" =
// the root session, otherwise a sub-agent that may launch its own). Every tool
// sees only the sub-agents that agent launched.
func especificacoesDe(g *Gerente, dono string) []tools.Spec {
	p := g.Prefixo()
	return []tools.Spec{spawnSpecDe(g, p, dono), statusSpecDe(g, p, dono), cancelSpecDe(g, p, dono)}
}

// ── spawn: the manager's launcher tool; its name IS the prefix ────────────
// (opencode convention: the tool exposed to the parent is a single lowercase
// name, "subagent" by default; status/result get the prefix as a family).

func spawnSpec(g *Gerente, prefix string) tools.Spec { return spawnSpecDe(g, prefix, "") }

func spawnSpecDe(g *Gerente, prefix, dono string) tools.Spec {
	return tools.Spec{
		Name: prefix,
		Description: "Call it ONCE per turn, with all requests in prompts[]. Launches one or SEVERAL sub-agents at once, in the BACKGROUND, and returns their ids immediately. " +
			"Each sub-agent runs on its own with the shell, file, search and web tools. It does NOT have your MCP server tools, cannot see this " +
			"conversation and cannot wait or be woken: never give it a waiting, watching or scheduled task — do that yourself with shell background. " +
			"Sub-agents form at most three levels (you, your sub-agents, theirs): a sub-agent launched by a sub-agent cannot launch more. There is no limit on count or concurrency: they all start together. " +
			"You cannot wait for them: when each sub-agent finishes, fails or dies, its result arrives " +
			"on its own as a new message (usually a new turn). A second call in the same turn is REJECTED with an error. " +
			"Never launch tasks to pass the time or to wait. After launching, only do work that does not " +
			"depend on the results, or END THE TURN telling the user what you launched and that you are waiting. " +
			"" + prefix + "_status only reports progress when the user asks; it is not a way to wait.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"prompts": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "one complete, self-contained instruction per sub-agent; N items = N sub-agents in parallel",
				},
				"model": map[string]any{
					"type": "string",
					"description": "optional model id (same provider) for ALL sub-agents of this call. Omit it to use your own model, " +
						"which is the right default; set it only when the user asked for a specific model or the task clearly calls for one",
				},
				"models": map[string]any{
					"type":  "array",
					"items": map[string]any{"type": "string"},
					"description": "optional, one model id per entry of prompts (same order; \"\" = your own model). " +
						"Use it to give only some sub-agents a different model. Overrides model for the entries it fills",
				},
			},
		},
		Exec: func(ctx context.Context, _ string, raw json.RawMessage) (string, error) {
			var c struct {
				Prompt  string   `json:"prompt"`
				Prompts []string `json:"prompts"`
				Model   string   `json:"model"`
				Models  []string `json:"models"`
			}
			if err := json.Unmarshal(raw, &c); err != nil {
				return "", fmt.Errorf("invalid input: %w", err)
			}
			if len(c.Models) > len(c.Prompts) {
				return "", fmt.Errorf("models has %d entries but prompts has %d: give one model per prompt (\"\" = your own)", len(c.Models), len(c.Prompts))
			}
			var requests, wanted []string
			if strings.TrimSpace(c.Prompt) != "" {
				requests = append(requests, c.Prompt)
				wanted = append(wanted, strings.TrimSpace(c.Model))
			}
			for i, p := range c.Prompts {
				if strings.TrimSpace(p) == "" {
					continue
				}
				m := strings.TrimSpace(c.Model)
				if i < len(c.Models) && strings.TrimSpace(c.Models[i]) != "" {
					m = strings.TrimSpace(c.Models[i])
				}
				requests = append(requests, p)
				wanted = append(wanted, m)
			}
			if len(requests) == 0 {
				return "", fmt.Errorf("provide prompts (or prompt)")
			}
			// Validate every model BEFORE launching anything: a bad id fails
			// the whole call (and does not use up the turn's single launch).
			cfgs := make([]config.Config, len(requests))
			for i, m := range wanted {
				cfg, err := g.resolverModeloDe(ctx, dono, m)
				if err != nil {
					return "", err
				}
				cfgs[i] = cfg
			}
			// One launch per turn. With no tool to wait, the model once
			// launched "dummy" sub-agents just to pass the time; a second call
			// in the same turn is rejected and told to end the turn.
			if !g.firstSpawnOfTurn(dono, ctx) {
				return "", fmt.Errorf("%s", "sub-agents were already launched this turn; put them all in a single "+
					prefix+" call with prompts[]. Do not launch tasks to wait: END THE TURN now "+
					"telling the user — the results arrive on their own as new messages")
			}
			var ids []string
			for i, p := range requests {
				// nil ctx: the task lives in the manager's long-lived context
				// (for a nested one, its owner's), not the turn's: the turn may
				// end and the sub-agent keeps going.
				id, err := g.spawnDe(dono, nil, p, &cfgs[i])
				if err != nil {
					return "", err
				}
				ids = append(ids, id)
			}
			return fmt.Sprintf("%d sub-agent(s) launched: %s. Each result arrives on its own as a new message "+
				"when it finishes. Do not spawn again this turn: only do work that does not depend on the "+
				"results, or end the turn now telling the user what you launched.",
				len(ids), strings.Join(ids, ", ")), nil
		},
	}
}

// ── <prefix>_status ────────────────────────────────────────────────────────

// StatusIntervaloMinimo is the shortest time between two FULL status reports,
// counted from the last launch or the last full report. Inside the window the
// tool answers with one line per task and an order to end the turn, so a model
// that polls gets nothing new to chew on and no reason to loop. Never blocks.
const StatusIntervaloMinimo = 60 * time.Second

func statusSpec(g *Gerente, prefix string) tools.Spec { return statusSpecDe(g, prefix, "") }

func statusSpecDe(g *Gerente, prefix, dono string) tools.Spec {
	return tools.Spec{
		Name: prefix + "_status",
		Description: "Non-blocking snapshot of the sub-agents: id, state (running/completed/failed/cancelled), age " +
			"and what each one is doing now. Use it ONLY when the user asks how they are going. It is NOT a way to " +
			"wait: results, failures and crashes arrive on their own as a new message. Calling it again within " +
			"60 s returns only a short state list.",
		Schema: map[string]any{"type": "object", "properties": map[string]any{}},
		Exec: func(context.Context, string, json.RawMessage) (string, error) {
			return g.statusReportDe(dono), nil
		},
	}
}

// statusReport builds the status text and applies the anti-polling guard.
func (g *Gerente) statusReport() string { return g.statusReportDe("") }

// statusReportDe reports only the sub-agents launched by task dono.
func (g *Gerente) statusReportDe(dono string) string {
	var fotos []Tarefa
	for _, f := range g.Fotos() {
		if f.Dono == dono {
			fotos = append(fotos, f)
		}
	}
	if len(fotos) == 0 {
		return "no sub-agents yet"
	}
	now := g.clock()
	active := 0
	var newest time.Time
	for i := range fotos {
		if fotos[i].TerminadaEm.IsZero() {
			active++
		}
		if fotos[i].Criada.After(newest) {
			newest = fotos[i].Criada
		}
	}
	g.mu.Lock()
	ref := g.lastStatus[dono]
	if newest.After(ref) {
		ref = newest
	}
	short := active > 0 && now.Sub(ref) < StatusIntervaloMinimo
	if !short {
		if g.lastStatus == nil {
			g.lastStatus = map[string]time.Time{}
		}
		g.lastStatus[dono] = now
	}
	g.mu.Unlock()

	var sb strings.Builder
	for i := range fotos {
		t := &fotos[i]
		fmt.Fprintf(&sb, "%s %s %s", t.ID, t.Estado, ageText(now, t))
		if t.Modelo != "" {
			fmt.Fprintf(&sb, " [%s]", t.Modelo)
		}
		if !short {
			fmt.Fprintf(&sb, " | %s", lastActivity(t))
		}
		sb.WriteString("\n")
	}
	switch {
	case active == 0:
		sb.WriteString("\nNone is running. Results that were not delivered yet arrive as a message.\n")
	case short:
		sb.WriteString("\nStatus was just checked. Do NOT call it again: END THE TURN now. The result of each " +
			"sub-agent (success, error or crash) arrives on its own as a new message.\n")
	default:
		fmt.Fprintf(&sb, "\n%d still running. Tell the user and END THE TURN: each result (success, error or crash) "+
			"arrives on its own as a new message. Do not poll.\n", active)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// lastActivity is a one-line description of what a task did last.
func lastActivity(t *Tarefa) string {
	if t.TerminadaEm.IsZero() {
		ev := t.conversa
		for i := len(ev) - 1; i >= 0; i-- {
			e := ev[i]
			switch e.Tipo {
			case EventoToolCall:
				state := "running"
				if !e.Executando {
					state = "done"
					if e.Erro {
						state = "failed"
					}
				}
				return fmt.Sprintf("tool %s (%s); %d tool calls so far", e.Nome, state, len(t.transcript))
			case EventoResposta, EventoNota, EventoPensamento:
				return e.Tipo + ": " + excerpt(e.Texto, 160)
			}
		}
		return "starting"
	}
	switch t.Estado {
	case Completed:
		if strings.TrimSpace(t.Resultado) == "" {
			return "finished with no final text"
		}
		return "finished: " + excerpt(t.Resultado, 160)
	default:
		return "error: " + orEmpty(t.Erro)
	}
}

func excerpt(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

// ageText summarizes the relevant time: for finished tasks, from creation to
// the end; for pending ones, from creation until now.
func ageText(now time.Time, t *Tarefa) string {
	ref := t.TerminadaEm
	if ref.IsZero() {
		ref = now
	}
	d := ref.Sub(t.Criada).Round(time.Second)
	if d < 0 {
		d = 0
	}
	return d.String()
}

// ── <prefix>_cancel ────────────────────────────────────────────────────────

// cancelSpec lets the parent stop a sub-agent that is queued or running when the
// user asks for it. Cancelar was only reachable from the CLI (/tasks cancel);
// without this tool the model had no way to honour "kill the sub-agent".
func cancelSpec(g *Gerente, prefix string) tools.Spec { return cancelSpecDe(g, prefix, "") }

func cancelSpecDe(g *Gerente, prefix, dono string) tools.Spec {
	return tools.Spec{
		Name: prefix + "_cancel",
		Description: "Stops a sub-agent that is queued or running. Use it ONLY when the user asks to stop or kill a sub-agent, " +
			"or when its work is no longer needed. The id comes from " + prefix + " or " + prefix + "_status. " +
			"A running task stops within moments; its final state arrives as a message like any other result.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{"type": "string", "description": "task id, as returned by " + prefix + " or " + prefix + "_status"},
			},
			"required": []string{"id"},
		},
		Exec: func(_ context.Context, _ string, raw json.RawMessage) (string, error) {
			var c struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(raw, &c)
			id := strings.TrimSpace(c.ID)
			if id == "" {
				return "", fmt.Errorf("id is required")
			}
			cp, ok := g.snapshot(id)
			if !ok || cp.Dono != dono {
				return "", fmt.Errorf("task %s not found", id)
			}
			if g.Cancelar(id) {
				return fmt.Sprintf("task %s: cancel requested (was %s)", id, cp.Estado), nil
			}
			return fmt.Sprintf("task %s: nothing to cancel (state %s)", id, cp.Estado), nil
		},
	}
}

// ── <prefix>_result ────────────────────────────────────────────────────────

func resultSpec(g *Gerente, prefix string) tools.Spec {
	return tools.Spec{
		Name: prefix + "_result",
		Description: "Returns the FINAL result of a sibling task. completed: the sub-agent's text " +
			"(past 16 KiB, head and tail plus a file with the whole text); failed: one line with the error; queued/running/cancelled: one line with the state.",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{"type": "string", "description": "task id, as returned by " + prefix + "_status"},
			},
			"required": []string{"id"},
		},
		Exec: func(_ context.Context, _ string, raw json.RawMessage) (string, error) {
			var c struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(raw, &c)
			id := strings.TrimSpace(c.ID)
			if id == "" {
				return "", fmt.Errorf("id is required")
			}
			cp, ok := g.snapshot(id)
			if !ok {
				return "", fmt.Errorf("task %s not found", id)
			}
			g.markDelivered(id)
			switch cp.Estado {
			case Completed:
				if strings.TrimSpace(cp.Resultado) == "" {
					return fmt.Sprintf("task %s completed with no final text", id), nil
				}
				return truncate(cp.Resultado, TetoResultado, id), nil
			case Failed:
				return fmt.Sprintf("task %s failed: %s", id, orEmpty(cp.Erro)), nil
			case Cancelled:
				return fmt.Sprintf("task %s cancelled%s", id, suffix(cp.Erro)), nil
			case Queued:
				return fmt.Sprintf("task %s starting", id), nil
			case Running:
				return fmt.Sprintf("task %s running", id), nil
			default:
				return fmt.Sprintf("task %s in state %q", id, cp.Estado), nil
			}
		},
	}
}

// truncate applies the cap keeping the start and the END of the result, where
// the conclusion is, and saves the whole text to a file the parent can read.
func truncate(s string, limit int, id string) string {
	if len(s) <= limit {
		return s
	}
	head, tail := limit/4, len(s)-(limit-limit/4)
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	for tail < len(s) && !utf8.RuneStart(s[tail]) {
		tail++
	}
	where := "the full text could not be saved"
	if path, err := saveResult(id, s); err == nil {
		where = "full text in " + path + " — read it with read/grep"
	}
	return fmt.Sprintf("%s\n\n[result of task %s: %d bytes omitted from the middle; %s]\n\n%s", s[:head], id, tail-head, where, s[tail:])
}

// saveResult writes a long result under the temp dir, private to the user.
func saveResult(id, text string) (string, error) {
	dir := filepath.Join(os.TempDir(), "barroso-harness", "subagents")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(text))
	path := filepath.Join(dir, id+"-"+hex.EncodeToString(sum[:8])+".txt")
	return path, os.WriteFile(path, []byte(text), 0o600)
}

func orEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(no detail)"
	}
	return s
}

func suffix(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return ": " + s
}

// AvisoTerminadas builds the message the parent receives when sub-agents
// finish: one block per task with the result (or the error) and, at the end,
// how many are still running. The "[subagents]" prefix lets the screen and
// the session title recognize the message as a notice, not user speech.
func AvisoTerminadas(ts []Tarefa, active int) string {
	var sb strings.Builder
	sb.WriteString("[subagents] Sub-agents finished:\n")
	for i := range ts {
		t := &ts[i]
		dur := t.TerminadaEm.Sub(t.Criada).Round(time.Second)
		fmt.Fprintf(&sb, "\n## %s %s (%s)\n", t.ID, t.Estado, dur)
		switch t.Estado {
		case Completed:
			if strings.TrimSpace(t.Resultado) == "" {
				sb.WriteString("(no final text)\n")
			} else {
				sb.WriteString(truncate(t.Resultado, TetoResultado, t.ID) + "\n")
			}
		default:
			sb.WriteString("error: " + orEmpty(t.Erro) + "\n")
			sb.WriteString("(this sub-agent did NOT produce a result: relaunch it in a LATER turn, or go on without it)\n")
		}
	}
	if active > 0 {
		fmt.Fprintf(&sb, "\n%d sub-agent(s) still running; their results will arrive the same way.\n", active)
	} else {
		sb.WriteString("\nNo sub-agents running now.\n")
	}
	return sb.String()
}
