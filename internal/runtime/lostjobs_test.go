package runtime

import (
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// ── jobs lost in a restart ───────────────────────────────────────────────

func TestResumeReportsLostJobsOnce(t *testing.T) {
	st := testStore(t)
	const id = "bh-20261231000000-0001"
	s := NewSessionWithStore(chatTestConfig("http://unused", "fake", "k"), st, id)
	s.record("user_message", map[string]any{"role": "user", "content": "wake me in an hour"})
	s.record("assistant", map[string]any{"role": "assistant", "content": "ok, waiting"})
	journal := s.JobJournal()
	journal(tools.JobStartedEvent, map[string]any{"key": "gone/job-7", "id": "job-7", "command": "sleep 3600; echo NEXT"})
	journal(tools.JobStartedEvent, map[string]any{"key": "gone/job-8", "id": "job-8", "command": "echo done"})
	journal(tools.JobEndedEvent, map[string]any{"key": "gone/job-8"})

	for pass := 1; pass <= 2; pass++ {
		r := NewSessionWithStore(s.config, st, id)
		if err := r.Resume(); err != nil {
			t.Fatal(err)
		}
		h := r.History()
		if len(h) != 3 {
			t.Fatalf("pass %d: history %+v", pass, h)
		}
		last := h[2]
		if last.Role != "user" || !strings.HasPrefix(last.Conteudo, "[shell] Background jobs finished: lost") ||
			!strings.Contains(last.Conteudo, "## job-7 lost") || !strings.Contains(last.Conteudo, "sleep 3600") ||
			strings.Contains(last.Conteudo, "job-8") {
			t.Fatalf("pass %d: notice %q", pass, last.Conteudo)
		}
	}
}

func TestResumeWithoutLostJobsAddsNothing(t *testing.T) {
	st := testStore(t)
	const id = "bh-20261231000000-0002"
	s := NewSessionWithStore(chatTestConfig("http://unused", "fake", "k"), st, id)
	s.record("user_message", map[string]any{"role": "user", "content": "hi"})
	r := NewSessionWithStore(s.config, st, id)
	if err := r.Resume(); err != nil {
		t.Fatal(err)
	}
	if len(r.History()) != 1 {
		t.Fatalf("%+v", r.History())
	}
	if NewSession(s.config).JobJournal() != nil {
		t.Fatal("no log, no journal")
	}
}

// The journal stays with the log the job was started in.
func TestJobJournalIsBoundToItsSession(t *testing.T) {
	st := testStore(t)
	s := NewSessionWithStore(chatTestConfig("http://unused", "fake", "k"), st, "bh-20261231000000-0003")
	journal := s.JobJournal()
	s.Attach(st, "bh-20261231000000-0004")
	journal(tools.JobStartedEvent, map[string]any{"key": "gone/job-1", "id": "job-1"})
	if n := len(s.EventosDeTipo(tools.JobStartedEvent)); n != 0 {
		t.Fatalf("record followed the session switch: %d", n)
	}
	s.Attach(st, "bh-20261231000000-0003")
	if n := len(s.EventosDeTipo(tools.JobStartedEvent)); n != 1 {
		t.Fatalf("record missing: %d", n)
	}
}
