package runtime

import (
	"github.com/ruanbarroso/barroso-harness/internal/dealer"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// JobJournal returns a recorder bound to the session log in use now (nil
// without persistence): a later /new does not move the records of a job that
// is already running.
func (s *Session) JobJournal() tools.Journal {
	if !s.Persistente() {
		return nil
	}
	st, id := s.store, s.sessionID
	return func(kind string, payload map[string]any) { _, _ = st.StoreEvent(id, kind, payload) }
}

// reportLostJobs adds to a resumed transcript the notice of the background
// jobs that died with an earlier process. It is logged, so it happens once.
func (s *Session) reportLostJobs() {
	var records []tools.JobRecord
	for _, e := range s.EventosDeTipo(tools.JobStartedEvent, tools.JobEndedEvent) {
		records = append(records, tools.JobRecord{Kind: e.Kind, Payload: e.Payload})
	}
	lost := tools.LostJobs(records)
	if len(lost) == 0 {
		return
	}
	text := tools.AvisoJobsPerdidos(lost)
	s.history = append(s.history, dealer.Mensagem{Role: "user", Conteudo: text})
	s.record("user_message", map[string]any{"role": "user", "content": text, "notice": true})
	for _, j := range lost {
		s.record(tools.JobEndedEvent, map[string]any{"key": j.Key, "lost": true})
	}
}
