// /tasks: the user sees and controls the sub-agents the model spawned.
//
// subagent / subagent_status / subagent_result are MODEL tools. Without this
// command, background tasks were only visible by asking the model itself —
// and there was no way to cancel a stuck one.
package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/mcp"
	"github.com/ruanbarroso/barroso-harness/internal/skills"
	"github.com/ruanbarroso/barroso-harness/internal/subagent"
)

// cmdTasks handles `/tasks`, `/tasks <id>` and `/tasks cancel <id>`. A nil g
// means a path without wiring (the default Montar always creates the
// manager) — so explain instead of failing silently.
func cmdTasks(out io.Writer, g *subagent.Gerente, arg string) {
	if g == nil {
		warnFmt(out, "sub-agents unavailable in this session: the tool catalog did not go through the default wiring")
		return
	}
	fields := strings.Fields(arg)
	switch {
	case len(fields) == 0:
		listTasks(out, g.Fotos())
	case fields[0] == "cancel" || fields[0] == "cancelar": // "cancelar": legacy alias
		if len(fields) < 2 {
			warnFmt(out, "usage: /tasks cancel <id>")
			return
		}
		if g.Cancelar(fields[1]) {
			okFmt(out, "task "+fields[1]+" canceled")
		} else {
			warnFmt(out, "nothing to cancel in "+fields[1]+" (unknown or already finished)")
		}
	default:
		showTask(out, g.Fotos(), fields[0])
	}
}

// listTasks prints one line per task and a per-state summary.
func listTasks(out io.Writer, ts []subagent.Tarefa) {
	if len(ts) == 0 {
		fmt.Fprintln(out, dimf("no tasks in this session"))
		return
	}
	counts := map[string]int{}
	ts = treeOrder(ts)
	for i := range ts {
		t := &ts[i]
		counts[t.Estado]++
		fmt.Fprintf(out, "%s%s %s %s %s\n",
			dimf(taskIndent(t)),
			cyanf(fmt.Sprintf("%-4s", t.ID)),
			stateColor(t.Estado),
			dimf(fmt.Sprintf("%6s", taskDuration(t))),
			oneLine(t.Prompt, 70),
		)
	}
	parts := []string{}
	for _, e := range []string{subagent.Running, subagent.Queued, subagent.Completed, subagent.Failed, subagent.Cancelled} {
		if counts[e] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[e], e))
		}
	}
	fmt.Fprintln(out, dimf(strings.Join(parts, " · ")+" — /tasks <id> for details, /tasks cancel <id> to cancel"))
}

// showTask shows the prompt, state, result/error and the tool trail.
func showTask(out io.Writer, ts []subagent.Tarefa, id string) {
	for i := range ts {
		t := &ts[i]
		if t.ID != id {
			continue
		}
		fmt.Fprintf(out, "%s %s %s\n", cyanf(t.ID), stateColor(t.Estado), dimf(taskDuration(t)))
		if t.Dono != "" {
			fmt.Fprintln(out, dimf("spawned by: ")+t.Dono+dimf(" (sub-agent of a sub-agent)"))
		}
		if kids := childIDs(ts, t.ID); len(kids) > 0 {
			fmt.Fprintln(out, dimf("sub-agents: ")+strings.Join(kids, ", "))
		}
		fmt.Fprintln(out, dimf("prompt: ")+t.Prompt)
		if events := t.Conversa(); len(events) > 0 {
			printTaskConversation(out, events)
		} else {
			// Older task snapshots (or tasks created before conversation capture)
			// still have the concise trace and final result.
			for _, l := range t.Transcricao() {
				fmt.Fprintln(out, dimf("  "+l))
			}
			if t.Resultado != "" {
				fmt.Fprintln(out, t.Resultado)
			}
		}
		if t.Erro != "" {
			fmt.Fprintln(out, redf("error: ")+t.Erro)
		}
		return
	}
	warnFmt(out, "task "+id+" does not exist (/tasks lists them)")
}

// printTaskConversation writes the same ordered activity the full-screen
// inspector exposes: thoughts, intermediate notes, tool calls/results and text.
func printTaskConversation(out io.Writer, events []subagent.Evento) {
	for _, e := range events {
		switch e.Tipo {
		case subagent.EventoPensamento:
			fmt.Fprintln(out, dimf("+ Thought"), dimf("· "+e.Duracao.Round(100*time.Millisecond).String()))
			printIndented(out, e.Texto, "  ")
		case subagent.EventoUsuario:
			fmt.Fprintln(out, dimf("> You"))
			printIndented(out, e.Texto, "  ")
		case subagent.EventoNota:
			printIndented(out, e.Texto, "  ")
		case subagent.EventoToolCall:
			_, label := toolLabel(e.Nome, e.Args, e.Texto, false)
			if e.Executando {
				label = "⠋ " + label
			}
			fmt.Fprintln(out, dimf("  "+label))
			if e.Texto != "" {
				printIndented(out, e.Texto, "    ")
			}
		case subagent.EventoResposta:
			printIndented(out, e.Texto, "")
		case subagent.EventoSistema:
			fmt.Fprintln(out, yellowf("  "+e.Texto))
		}
	}
}

func printIndented(out io.Writer, text, prefix string) {
	for _, line := range strings.Split(cleanOutput(text), "\n") {
		fmt.Fprintln(out, prefix+line)
	}
}

func stateColor(e string) string {
	label := fmt.Sprintf("%-9s", e)
	switch e {
	case subagent.Running:
		return yellowf(label)
	case subagent.Completed:
		return greenf(label)
	case subagent.Failed:
		return redf(label)
	default:
		return dimf(label)
	}
}

// taskDuration: how long it ran (finished) or has been running (in progress).
func taskDuration(t *subagent.Tarefa) string {
	if t.Inicada.IsZero() {
		return "-"
	}
	end := t.TerminadaEm
	if end.IsZero() {
		end = time.Now()
	}
	return end.Sub(t.Inicada).Round(time.Second).String()
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// listSkills shows the skills invocable with /<name>.
func listSkills(out io.Writer, skillList []skills.Skill) {
	if len(skillList) == 0 {
		fmt.Fprintln(out, dimf("no skills: create .barroso/skills/<name>/SKILL.md in the project or in ~/.barroso-harness/skills"))
		return
	}
	for _, s := range skillList {
		desc := oneLine(s.Descricao, 70)
		if desc == "" {
			desc = dimf("(no description)")
		}
		fmt.Fprintf(out, "%s %s %s\n", cyanf("/"+s.Nome), desc, dimf("("+s.Fontes+")"))
	}
	fmt.Fprintln(out, dimf("/<name> [arguments] runs the skill"))
}

// listMCPs prints the MCP servers wired at startup and whether each one is
// still connected (/mcps). Read-only: the connections are owned by the startup
// wiring, so there is nothing to toggle live.
func listMCPs(out io.Writer, cs []*mcp.Cliente) {
	if len(cs) == 0 {
		fmt.Fprintln(out, dimf("no MCP servers configured"))
		return
	}
	for _, c := range cs {
		state := greenf("connected")
		if c.Falhou() {
			state = redf("error")
		}
		fmt.Fprintf(out, "%s %s %s\n", cyanf(c.Fonte()), state, dimf(c.Transporto()))
	}
}

// treeOrder puts every sub-agent right after the task that spawned it, so a
// grandchild is listed under its parent. Within one owner the creation order is
// kept. A task whose owner is not in the list (e.g. not restored) counts as a
// root, so nothing disappears.
func treeOrder(ts []subagent.Tarefa) []subagent.Tarefa {
	nested := false
	for i := range ts {
		if ts[i].Dono != "" {
			nested = true
			break
		}
	}
	if !nested {
		return ts
	}
	known := make(map[string]bool, len(ts))
	for i := range ts {
		known[ts[i].ID] = true
	}
	kids := map[string][]int{}
	var roots []int
	for i := range ts {
		if ts[i].Dono != "" && known[ts[i].Dono] {
			kids[ts[i].Dono] = append(kids[ts[i].Dono], i)
		} else {
			roots = append(roots, i)
		}
	}
	out := make([]subagent.Tarefa, 0, len(ts))
	seen := make(map[string]bool, len(ts))
	var walk func(i int)
	walk = func(i int) {
		if seen[ts[i].ID] {
			return
		}
		seen[ts[i].ID] = true
		out = append(out, ts[i])
		for _, k := range kids[ts[i].ID] {
			walk(k)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	for i := range ts { // owner cycles cannot happen, but never drop a task
		walk(i)
	}
	return out
}

// taskIndent is the tree prefix of a task: none for a child of the main
// conversation, "└ " per level below it.
func taskIndent(t *subagent.Tarefa) string {
	if t.Prof < 2 && t.Dono == "" {
		return ""
	}
	n := max(1, t.Prof-1)
	return strings.Repeat("  ", n-1) + "└ "
}

// taskTitle is "<indent><id>  <prompt>" as used by the bar and the dialogs.
func taskTitle(t *subagent.Tarefa, promptWidth int) string {
	return taskIndent(t) + t.ID + "  " + oneLine(t.Prompt, promptWidth)
}

// childIDs lists the tasks spawned by the given task, in creation order.
func childIDs(ts []subagent.Tarefa, owner string) []string {
	var ids []string
	for i := range ts {
		if ts[i].Dono == owner {
			ids = append(ids, ts[i].ID)
		}
	}
	return ids
}
