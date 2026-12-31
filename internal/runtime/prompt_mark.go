package runtime

// A host that runs the same prompt again after a failed turn (bh -acp does it
// for sub-agent and background-job notices) must not append the same user
// message twice. The PromptMark, carried by the ctx of Send, remembers that
// the prompt is already in the transcript.

import (
	"context"

	"github.com/ruanbarroso/barroso-harness/internal/dealer"
)

// PromptMark follows one prompt across attempts. The zero value means "not
// recorded yet". It is not safe for concurrent use: one Send at a time.
type PromptMark struct {
	// Recorded is set once the prompt joined the transcript.
	Recorded bool
	// end is the transcript length when the attempt that carried it finished.
	end int
}

type promptMarkKey struct{}

// WithPromptMark attaches m to the ctx of a Send.
func WithPromptMark(ctx context.Context, m *PromptMark) context.Context {
	return context.WithValue(ctx, promptMarkKey{}, m)
}

func promptMarkFrom(ctx context.Context) *PromptMark {
	m, _ := ctx.Value(promptMarkKey{}).(*PromptMark)
	return m
}

// pending reports that the prompt is in the transcript and nothing happened
// since: the request can go out as the history stands.
func (m *PromptMark) pending(history []dealer.Mensagem) bool {
	return m != nil && m.Recorded && m.end == len(history)
}

// KeepPrompt records a user message that never got a turn of its own (the turn
// was blocked or cancelled before recording it), so it is not lost. Call only
// while no turn of the session is running.
func (s *Session) KeepPrompt(text string) {
	s.history = append(s.history, dealer.Mensagem{Role: "user", Conteudo: text})
	s.record("user_message", map[string]any{"role": "user", "content": text})
}
