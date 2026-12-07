package acp

// Sub-agent notices over ACP. The `subagent` tool launches children in the
// background and returns at once; each result arrives later as a new turn of
// the parent. The REPL and -p already did that (AoTerminar → AvisoTerminadas →
// a turn). In -acp nobody registered AoTerminar, so the children ran and their
// results were lost: the parent never got the new turn and the client never
// learned the children had finished.
//
// Contract with the client (the Agents connector reads exactly this):
//
//   - initialize advertises agentCapabilities._meta["barroso/subagentNotices"]=true
//     when the host wired notices (HabilitarAvisosSubagentes).
//   - when sub-agents finish, the agent waits for the session's in-flight turn
//     to end, then emits a user_message_chunk with the notice text
//     ("[subagents] Sub-agents finished: ## tN <state> (<dur>) ...") and runs
//     that text as a turn of the parent on its own, streaming the usual
//     session/update notifications;
//   - that self-started turn has no session/prompt to answer, so its end is a
//     session_info_update with _meta["barroso/turnEnd"] = {"state": "completed"
//     | "failed" | "cancelled"[, "error": "..."]}.
//
// A client session/prompt that arrives during a self-started turn goes into
// the session's prompt queue (prompt_queue.go): it runs as soon as that turn
// ends. session/cancel cancels the turn in flight (self-started or not).

import (
	"context"
	"fmt"
	"io"
	"time"
)

// maxNoticeRetries bounds how many times a notice turn that failed (provider
// down, panic, transient error) is run again. The notice is never dropped on
// the first failure: the parent must not be left in the dark about results it
// is waiting for.
const maxNoticeRetries = 6

// noticeBackoff is the wait before retry n (1-based). A variable so tests can
// shrink it.
var noticeBackoff = func(n int) time.Duration {
	d := 5 * time.Second << (n - 1)
	if d > 2*time.Minute {
		d = 2 * time.Minute
	}
	return d
}

// noticeSourcer is implemented by a Turno that can deliver notices in the
// middle of a turn (runtime.Session does).
type noticeSourcer interface {
	SetNoticeSource(fetch func() (string, bool))
}

// SubagentNoticesCap is the _meta key advertised in agentCapabilities.
const SubagentNoticesCap = "barroso/subagentNotices"

// SubagentActivityCap announces tagged live events from child tasks.
const SubagentActivityCap = "barroso/subagentActivity"

// SubagentActivityMeta marks a session/update as belonging to one child task.
const SubagentActivityMeta = "barroso/subagentActivity"

// TurnEndMeta is the _meta key of the session_info_update that closes a turn
// the agent started on its own.
const TurnEndMeta = "barroso/turnEnd"

// HabilitarAvisosSubagentes turns the capability on. The host calls it when it
// will call AvisarSubagentes for the sessions it creates.
func (a *Agente) HabilitarAvisosSubagentes() { a.subNotices.Store(true) }

// AvisarSubagentes tells the agent that sub-agents of sessionID finished.
// fetch returns the notice text for the tasks not yet delivered (and marks them
// delivered); ok=false means there is nothing new. Safe to call from any
// goroutine and any number of times: notices that arrive together become one
// turn, and nothing is delivered while another turn of the session is running.
func (a *Agente) AvisarSubagentes(sessionID string, fetch func() (string, bool)) {
	a.mu.Lock()
	s, ok := a.sessions[sessionID]
	if !ok || a.wire == nil {
		a.mu.Unlock()
		a.logf("acp: sub-agent notice for unknown/unwired session %s ignored", sessionID)
		return
	}
	s.fetch = fetch
	// A turn that is running right now pulls the same notices between its
	// tool rounds (runtime.Session.SetNoticeSource).
	if ns, ok := s.turn.(noticeSourcer); ok {
		ns.SetNoticeSource(fetch)
	}
	if s.wake == nil {
		s.wake = make(chan struct{}, 1)
		w := a.wire
		go a.noticeLoop(s, w)
	}
	wake := s.wake
	a.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// noticeLoop delivers the notices of one session, one self-started turn at a
// time, never overlapping a client turn.
func (a *Agente) noticeLoop(s *session, w io.Writer) {
	for range s.wake {
		for a.deliverNotice(s, w) {
		}
	}
}

// deliverNotice waits for the session to be idle, claims it and runs one
// notice turn. It reports whether a turn ran (more may have finished meanwhile).
func (a *Agente) deliverNotice(s *session, w io.Writer) bool {
	a.mu.Lock()
	for s.cancel != nil {
		done := s.idle
		a.mu.Unlock()
		if done != nil {
			<-done
		}
		a.mu.Lock()
	}
	// A notice whose turn failed earlier is delivered again, together with
	// whatever finished meanwhile.
	text := s.retryText
	s.retryText = ""
	if fetch := s.fetch; fetch != nil {
		if more, ok := fetch(); ok && more != "" {
			if text != "" {
				text += "\n" + more
			} else {
				text = more
			}
		}
	}
	if text == "" {
		a.mu.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.autoCancel = cancel
	s.autoIdle = make(chan struct{})
	a.mu.Unlock()

	a.running.Add(1)
	defer a.running.Done()
	rend := &acpRenderer{a: a, w: w, session: s.id}
	rend.emit("user_message_chunk", map[string]any{"content": map[string]any{"type": "text", "text": text}})
	stop := a.keepalive(rend, ctx)
	err := a.sendGuarded(ctx, s, rend, text)
	stop()
	end := map[string]any{"state": "completed"}
	retry := false
	if err != nil {
		end["state"] = "failed"
		if ctx.Err() != nil {
			end["state"] = "cancelled"
		}
		end["error"] = errorMessage(err)
		a.logf("acp: sub-agent notice turn of session %s failed: %v", s.id, err)
		// A turn the client cancelled is a decision; any other failure keeps
		// the notice pending so the parent still learns the results.
		retry = ctx.Err() == nil
	} else {
		a.logf("acp: sub-agent notice turn of session %s completed", s.id)
	}
	rend.emit("session_info_update", map[string]any{"_meta": map[string]any{TurnEndMeta: end}})

	a.mu.Lock()
	s.autoCancel = nil
	cancel()
	idle := s.autoIdle
	s.autoIdle = nil
	var after time.Duration
	switch {
	case !retry:
		s.noticeRetries = 0
	case s.noticeRetries >= maxNoticeRetries:
		a.logf("acp: sub-agent notice of session %s gave up after %d retries; the text stays in the session history", s.id, s.noticeRetries)
		s.noticeRetries = 0
		retry = false
	default:
		s.noticeRetries++
		s.retryText = text
		after = noticeBackoff(s.noticeRetries)
	}
	wake := s.wake
	a.mu.Unlock()
	close(idle)
	// Prompts the client sent during this turn run now, before the next notice.
	a.startAfterAuto(s)
	if retry {
		a.logf("acp: sub-agent notice of session %s will be delivered again in %s", s.id, after)
		time.AfterFunc(after, func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		})
		return false
	}
	return true
}

// sendGuarded runs the notice turn and turns a panic into an error. Without
// it a panic would kill the delivery loop with the session marked busy
// forever: no later notice and no client prompt would ever run.
func (a *Agente) sendGuarded(ctx context.Context, s *session, rend *acpRenderer, text string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic in notice turn: %v", r)
		}
	}()
	return s.turn.Send(ctx, rend, s.cwd, text)
}
