package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/dealer"
	"github.com/ruanbarroso/barroso-harness/internal/runtime"
)

func TestEqualPastesKeepTheirOwnText(t *testing.T) {
	e := newEditor()
	e.AddToken(token{kind: tokenPasted, text: "[Pasted ~3 lines]", body: "DELETED"})
	e.AddToken(token{kind: tokenPasted, text: "[Pasted ~3 lines]", body: "KEPT"})
	e.BufferStart()
	if !e.deleteTokenAfter() {
		t.Fatal("first placeholder not removed")
	}
	if got := e.Expand(); got != "KEPT" {
		t.Fatalf("expand = %q", got)
	}
	if !tokenRe.MatchString(e.Text()) || tokenRe.FindString(e.Text()) != e.Text() {
		t.Fatalf("%q is not a whole token", e.Text())
	}
}

func TestDeleteWordKeepsTheLineBreak(t *testing.T) {
	e := newEditor()
	e.Insert("one\ntwo")
	e.DeleteWordBack()
	if e.Text() != "one\n" {
		t.Fatalf("%q", e.Text())
	}
	e.DeleteWordBack() // at the start of a line it still joins
	if e.Text() == "one\n" {
		t.Fatal("ctrl+w at column 0 did nothing")
	}
}

func TestUndeliveredSteerWaitsAfterInterrupt(t *testing.T) {
	sc, _ := newTestScreen(t, 80, 24, panelState{model: "m"})
	sc.requeue([]runtime.Steer{{Text: "later"}})
	sc.holdQueue()
	if !sc.queuePaused || len(sc.queued) != 1 {
		t.Fatalf("paused=%v queued=%d", sc.queuePaused, len(sc.queued))
	}
}

func TestCostIsPerTurn(t *testing.T) {
	sc, _ := newTestScreen(t, 80, 24, panelState{model: "m"})
	(&screenTurn{t: sc}).Custo(1.5)
	sc.Ocupado(true)
	defer sc.Ocupado(false)
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if sc.custoUSD != 0 {
		t.Fatal("previous model's cost carried over")
	}
}

func TestCommandLinesAreNotSteers(t *testing.T) {
	for s, want := range map[string]bool{"/exit": true, "/new": true, "/model x": true, "/skill\nargs": true, "/tmp/a.go fails": false, "fix it": false} {
		if isCommandLine(s) != want {
			t.Errorf("isCommandLine(%q) != %v", s, want)
		}
	}
}

func TestModelPickerCanBeCancelled(t *testing.T) {
	fakeHome(t)
	srv := fakeModelsProvider(t, "a", "b")
	defer srv.Close()
	cfg := config.Config{CurrentProvider: "p", Model: "gone", Providers: map[string]*config.Provider{"p": {BaseURL: srv.URL + "/v1", APIKey: "k"}}}
	io, _, _ := bridgeIO(t, "\n\n")
	done := make(chan error, 1)
	go func() { done <- selectModel(io, &cfg) }()
	select {
	case err := <-done:
		if !errors.Is(err, errCanceled) || cfg.Model != "gone" {
			t.Fatalf("err=%v model=%s", err, cfg.Model)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("picker did not end")
	}
}

func TestClipNeverSplitsARune(t *testing.T) {
	if got := clipRunes(strings.Repeat("é", 80), 60); got != strings.Repeat("é", 60)+"…" {
		t.Fatalf("%q", got)
	}
}

func TestTabsAreExpandedBeforeWrapping(t *testing.T) {
	for _, r := range wrapVis("a\tb", 40) {
		if strings.Contains(r, "\t") {
			t.Fatalf("%q", r)
		}
	}
}

func TestTurnSignalHandlerEndsWithTheTurn(t *testing.T) {
	p, _ := os.FindProcess(os.Getpid())
	io, _, _ := bridgeIO(t, "")
	io.cancelCh = make(chan struct{}, 1)
	quit := make(chan struct{})
	ctx, stop := io.turnContext(quit)
	defer stop()
	if err := p.Signal(syscall.SIGTERM); err != nil {
		t.Skip(err)
	}
	select {
	case <-quit:
	case <-time.After(5 * time.Second):
		t.Fatal("SIGTERM did not end the REPL")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("turn not cancelled")
	}
}

func TestReplayShowsLineAndNoticeApart(t *testing.T) {
	sc, _ := newTestScreen(t, 100, 40, panelState{model: "m"})
	replayHistory(sc, historyWith(withNotice("my request", "[subagents] Sub-agents finished:\n\n## t1 completed (1s)\nRESULT\n")))
	var texts []string
	for _, it := range sc.items {
		if it.kind == "user" {
			texts = append(texts, it.text)
		}
	}
	if len(texts) != 1 || texts[0] != "my request" {
		t.Fatalf("user boxes: %q", texts)
	}
}

func historyWith(user string) []dealer.Mensagem {
	return []dealer.Mensagem{{Role: "user", Conteudo: user}}
}

func TestHomeSaysWhichDefaultProviderIsInUse(t *testing.T) {
	for _, h := range []int{24, 40} {
		sc, _ := newTestScreen(t, 80, h, panelState{model: "m", notice: config.DefaultNotice})
		if got := screenText(sc.frame(), 80, h); !strings.Contains(got, config.DefaultNotice) {
			t.Fatalf("h=%d: %q", h, got)
		}
	}
}

// screenText is the frame as one string with runs of blanks collapsed.
func screenText(frame string, w, h int) string {
	rows := visualize(frame, w, h)
	var all []string
	for i := range h {
		all = append(all, rowAt(rows, i+1))
	}
	return strings.Join(strings.Fields(strings.Join(all, " ")), " ")
}
