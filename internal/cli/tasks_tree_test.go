package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/subagent"
)

func nestedTasks() []subagent.Tarefa {
	return []subagent.Tarefa{
		{ID: "t1", Prompt: "root child A", Estado: subagent.Running, Prof: 1},
		{ID: "t2", Prompt: "root child B", Estado: subagent.Completed, Prof: 1},
		{ID: "t3", Prompt: "grandchild of A", Estado: subagent.Running, Prof: 2, Dono: "t1"},
	}
}

func TestTreeOrderPutsGrandchildUnderOwner(t *testing.T) {
	got := treeOrder(nestedTasks())
	var ids []string
	for _, tk := range got {
		ids = append(ids, tk.ID)
	}
	if strings.Join(ids, ",") != "t1,t3,t2" {
		t.Fatalf("order = %v, want t1,t3,t2", ids)
	}
}

func TestTreeOrderKeepsOrphansAndFlatLists(t *testing.T) {
	flat := []subagent.Tarefa{{ID: "t1", Prof: 1}, {ID: "t2", Prof: 1}}
	if got := treeOrder(flat); len(got) != 2 || got[0].ID != "t1" {
		t.Fatalf("flat list changed: %+v", got)
	}
	orphan := []subagent.Tarefa{{ID: "t5", Prof: 2, Dono: "t4"}}
	if got := treeOrder(orphan); len(got) != 1 || got[0].ID != "t5" {
		t.Fatalf("orphan dropped: %+v", got)
	}
}

func TestListTasksIndentsGrandchild(t *testing.T) {
	var out bytes.Buffer
	listTasks(&out, nestedTasks())
	lines := strings.Split(out.String(), "\n")
	if !strings.Contains(lines[1], "└ ") || !strings.Contains(lines[1], "t3") {
		t.Fatalf("grandchild line not nested under t1: %q", lines[1])
	}
	if strings.Contains(lines[0], "└") || strings.Contains(lines[2], "└") {
		t.Fatalf("root children must not be indented: %q", lines)
	}
}

func TestShowTaskNamesOwnerAndChildren(t *testing.T) {
	var out bytes.Buffer
	showTask(&out, nestedTasks(), "t3")
	if !strings.Contains(out.String(), "spawned by: ") || !strings.Contains(out.String(), "t1") {
		t.Fatalf("grandchild detail lacks owner: %q", out.String())
	}
	out.Reset()
	showTask(&out, nestedTasks(), "t1")
	if !strings.Contains(out.String(), "sub-agents: ") || !strings.Contains(out.String(), "t3") {
		t.Fatalf("owner detail lacks children: %q", out.String())
	}
}
