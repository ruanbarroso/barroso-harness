package acp

// Prompt queue. A session/prompt that arrives while the session is busy (a
// client turn, or a turn the agent started on its own for a sub-agent notice)
// is no longer refused with -32001: it goes into a FIFO queue of the session
// and runs by itself when the turn ahead of it ends.
//
// Contract with the client:
//
//   - The response of a queued session/prompt is DEFERRED, exactly like the
//     response of a prompt that runs at once: it arrives when that prompt's
//     turn ends. A client that already waits for the response of its prompt
//     needs no change. (Answering at once with an "accepted" result would
//     make existing clients believe the turn was over.)
//   - Optional signal: initialize advertises
//     agentCapabilities._meta["barroso/promptQueue"]=true, and the agent emits
//     a session_info_update with _meta["barroso/promptQueue"] =
//     {"state": "queued", "requestId": <id of the session/prompt>,
//     "position": N, "depth": N} when the prompt is queued (position 1 = next
//     to run; it is the position at enqueue time) and {"state": "started",
//     "requestId": <id>} when it leaves the queue and starts. Clients that do
//     not know the key ignore it (same channel as the keepalive).
//   - While it waits, the prompt keeps the wire speaking with its own
//     "barroso/keepalive" notifications (status "running" + its requestId).
//   - The queue is bounded (maxQueuedPrompts); beyond that the prompt gets
//     -32001 (CodTurnoRodando), the old answer.
//
// Cancellation: session/cancel stops the turn that is running and does NOT
// discard the queue: the queued prompts are later, separate requests of the
// user, and the next one starts right after the cancelled turn ends. The
// client that wants to drop them too sends
// params._meta["barroso/clearQueue"]=true in the same session/cancel; each
// discarded prompt is answered with -32000. Closing the session
// (FecharSessao) or cancelling the Handle ctx always discards the queue.

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// PromptQueueCap is the _meta key advertised in agentCapabilities, used in the
// session_info_update that reports the queue state and in session/cancel to
// ask for the queue to be dropped (see ClearQueueMeta).
const PromptQueueCap = "barroso/promptQueue"

// ClearQueueMeta is the params._meta key of session/cancel that also discards
// the queued prompts of the session.
const ClearQueueMeta = "barroso/clearQueue"

// maxQueuedPrompts bounds the queue of one session.
const maxQueuedPrompts = 32

// queuedPrompt is a session/prompt accepted but not yet running.
type queuedPrompt struct {
	ctx    context.Context // Handle ctx: the prompt dies with it
	w      io.Writer
	reqID  json.RawMessage
	text   string
	queued bool // went through the queue (announces "started")
	// stopWait stops the keepalive that speaks for the prompt while it waits in
	// the queue. Set under Agente.mu right after enqueueLocked; nil if the
	// prompt never queued.
	stopWait func()
}

// startable is a prompt that left the queue (or arrived at an idle session)
// with the session already marked busy for it.
type startable struct {
	q      *queuedPrompt
	ctx    context.Context
	cancel context.CancelFunc
}

// claimLocked marks the session busy for q. a.mu held; s.cancel must be nil.
func (a *Agente) claimLocked(s *session, q *queuedPrompt) *startable {
	tctx, cancel := context.WithCancel(q.ctx)
	s.cancel = cancel
	s.idle = make(chan struct{})
	return &startable{q: q, ctx: tctx, cancel: cancel}
}

// advanceLocked pops the next runnable queued prompt and claims the session
// for it. Prompts whose ctx died, or all of them if the session was closed,
// are returned in dropped. a.mu held. With next == nil the caller releases the
// session.
func (a *Agente) advanceLocked(s *session) (next *startable, dropped []*queuedPrompt) {
	for len(s.queue) > 0 {
		q := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		if s.closed || q.ctx.Err() != nil {
			dropped = append(dropped, q)
			continue
		}
		return a.claimLocked(s, q), dropped
	}
	s.queue = nil
	return nil, dropped
}

// discard answers each prompt with an error and releases its slot in running.
func (a *Agente) discard(dropped []*queuedPrompt, reason string) {
	for _, q := range dropped {
		if q.stopWait != nil {
			q.stopWait()
		}
		msg := reason
		if msg == "" {
			msg = errorMessage(q.ctx.Err())
		}
		a.respond(q.w, NovoErro(q.reqID, CodErroAgente, msg))
		a.logf("acp: queued prompt discarded: %s", msg)
		a.running.Done()
	}
}

// enqueueLocked appends q to the queue. ok=false when it is full. a.mu held.
func (a *Agente) enqueueLocked(s *session, q *queuedPrompt) (position int, ok bool) {
	if len(s.queue) >= maxQueuedPrompts {
		return 0, false
	}
	q.queued = true
	s.queue = append(s.queue, q)
	a.running.Add(1)
	return len(s.queue), true
}

// waitKeepalive speaks for a prompt that waits in the queue: the connector gives
// up on 10 minutes of silence, and the keepalive of the turn ahead is not the
// prompt's own (a turn can last many minutes, and several can be ahead). It
// is the same "barroso/keepalive" status "running" notification, plus the
// requestId of the waiting prompt. The returned stop is idempotent.
func (a *Agente) waitKeepalive(s *session, q *queuedPrompt) func() {
	rend := &acpRenderer{a: a, w: q.w, session: s.id}
	t := time.NewTicker(keepaliveInterval)
	done := make(chan struct{})
	var once sync.Once
	go func() {
		defer t.Stop()
		for {
			select {
			case <-t.C:
				rend.emit("session_info_update", map[string]any{"_meta": map[string]any{
					"barroso/keepalive": map[string]any{"status": "running", "requestId": q.reqID},
				}})
			case <-done:
				return
			case <-q.ctx.Done():
				return
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}

// announceQueued tells the client the prompt is waiting.
func (a *Agente) announceQueued(s *session, w io.Writer, reqID json.RawMessage, position int) {
	rend := &acpRenderer{a: a, w: w, session: s.id}
	rend.emit("session_info_update", map[string]any{"_meta": map[string]any{
		PromptQueueCap: map[string]any{"state": "queued", "requestId": reqID, "position": position, "depth": position},
	}})
	a.logf("acp: prompt queued in session %s (position %d)", s.id, position)
}

// runTurn runs one prompt to the end, answers it, and hands the session to the
// next queued prompt, if any. The session stays busy across the hand-off (a
// concurrent prompt or notice never slips in), and the answer of this prompt is
// written before the next one starts, so the client never sees updates of the
// next turn ahead of the response of this one.
func (a *Agente) runTurn(s *session, st *startable) {
	defer a.running.Done()
	q := st.q
	rend := &acpRenderer{a: a, w: q.w, session: s.id}
	if q.stopWait != nil {
		q.stopWait()
	}
	if q.queued {
		rend.emit("session_info_update", map[string]any{"_meta": map[string]any{
			PromptQueueCap: map[string]any{"state": "started", "requestId": q.reqID},
		}})
	}
	// Keepalive: the turn is long (a provider round can take minutes) and the
	// connector gives up on 10 minutes of silence. A periodic notification —
	// progress, not content — keeps the wire speaking while the turn runs.
	stop := a.keepalive(rend, st.ctx)
	err := s.turn.Send(st.ctx, rend, s.cwd, q.text)
	stop()

	a.mu.Lock()
	idle := s.idle
	next, dropped := a.advanceLocked(s)
	if next == nil {
		s.cancel = nil
		s.idle = nil
	}
	a.mu.Unlock()
	if idle != nil {
		close(idle)
	}
	st.cancel()
	if err != nil {
		a.respond(q.w, NovoErro(q.reqID, CodErroAgente, errorMessage(err)))
		a.logf("acp: turn of session %s failed: %v", s.id, err)
	} else {
		a.respond(q.w, NovaResposta(q.reqID, map[string]any{}))
		a.logf("acp: turn of session %s completed", s.id)
	}
	a.discard(dropped, "")
	if next != nil {
		go a.runTurn(s, next) // its running slot was taken at enqueue
	}
}

// startAfterAuto hands the session to the first queued prompt when the turn the
// agent started on its own ends. Called by deliverNotice with a.mu NOT held.
func (a *Agente) startAfterAuto(s *session) {
	a.mu.Lock()
	var next *startable
	var dropped []*queuedPrompt
	if s.cancel == nil {
		next, dropped = a.advanceLocked(s)
	}
	a.mu.Unlock()
	a.discard(dropped, "")
	if next != nil {
		go a.runTurn(s, next)
	}
}

// FecharSessao closes a session: the turn in flight is cancelled, every queued
// prompt is answered with -32000 and discarded, and the session is forgotten.
// It reports whether the session existed. The ACP protocol of this agent has no
// session/close method; the host calls this when it drops a session.
func (a *Agente) FecharSessao(id string) bool {
	a.mu.Lock()
	s, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return false
	}
	delete(a.sessions, id)
	s.closed = true
	dropped := s.queue
	s.queue = nil
	c, auto := s.cancel, s.autoCancel
	a.mu.Unlock()
	if c != nil {
		c()
	}
	if auto != nil {
		auto()
	}
	a.discard(dropped, "session closed; queued prompt discarded")
	a.logf("acp: session %s closed", id)
	return true
}
