package subagent

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A child that goes silent is cancelled and reported as failed, so the parent
// is told instead of waiting forever.
func TestStalledChildIsFailedAndDelivered(t *testing.T) {
	oldLimit, oldEvery := StallLimite, stallInterval
	StallLimite, stallInterval = 150*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { StallLimite, stallInterval = oldLimit, oldEvery })

	_, cfg := newServer(t, "never", 10*time.Second, false) // provider answers after 10 s
	g := Novo(Config{Nome: "task"})
	g.Vincular(context.Background())
	g.ConfigPai(cfg)
	notified := make(chan struct{}, 4)
	g.AoTerminar(func() { notified <- struct{}{} })
	id, err := g.Spawn(context.Background(), "hang")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-notified:
	case <-time.After(5 * time.Second):
		t.Fatal("parent was never notified about the stalled child")
	}
	waitState(t, g, id, Failed)
	ts := g.Terminadas()
	if len(ts) != 1 || !strings.Contains(ts[0].Erro, "stalled") {
		t.Fatalf("stalled child not delivered as failed: %+v", ts)
	}
	msg := AvisoTerminadas(ts, g.Ativas())
	if !strings.Contains(msg, "## t1 failed") || !strings.Contains(msg, "did NOT produce a result") {
		t.Fatalf("notice:\n%s", msg)
	}
}

// If a worker exits without closing its task (any unforeseen path), the task is
// failed anyway: "running" with nobody behind it would leave the parent waiting.
func TestWorkerExitNeverLeavesTaskRunning(t *testing.T) {
	g := Novo(Config{Nome: "task"})
	tk := &Tarefa{ID: "t1", Estado: Running, Criada: time.Now()}
	g.tasks["t1"] = tk
	g.order = append(g.order, "t1")
	g.running = 1
	notified := make(chan struct{}, 1)
	g.AoTerminar(func() { notified <- struct{}{} })

	g.workerExit(tk, nil, tk.gen)

	select {
	case <-notified:
	default:
		t.Fatal("parent not notified")
	}
	ts := g.Terminadas()
	if len(ts) != 1 || ts[0].Estado != Failed || ts[0].Erro == "" {
		t.Fatalf("task left open: %+v", ts)
	}
}

// A panic in the child becomes a failed task that is delivered.
func TestWorkerPanicIsDelivered(t *testing.T) {
	g := Novo(Config{Nome: "task"})
	tk := &Tarefa{ID: "t1", Estado: Running, Criada: time.Now()}
	g.tasks["t1"] = tk
	g.order = append(g.order, "t1")
	g.running = 1
	g.workerExit(tk, "boom", tk.gen)
	ts := g.Terminadas()
	if len(ts) != 1 || ts[0].Estado != Failed || !strings.Contains(ts[0].Erro, "panic: boom") {
		t.Fatalf("panic not reported: %+v", ts)
	}
}
