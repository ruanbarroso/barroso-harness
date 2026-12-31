package runtime

import (
	"context"
	"strings"
	"testing"
)

// A prompt marked as recorded is not appended again, unless another turn ran
// in between; KeepPrompt adds one that never got a turn.
func TestPromptMarkAndKeepPrompt(t *testing.T) {
	srv, requests := failingAfterToolProvider(t)
	s := NewSession(chatTestConfig(srv.URL, "fake", "k"))
	s.Injetar(probeTool())
	cwd := t.TempDir()
	out := RendererDe(&strings.Builder{})
	var mark PromptMark
	ctx := WithPromptMark(context.Background(), &mark)
	if err := s.Send(ctx, out, cwd, "notice"); err == nil || !mark.Recorded {
		t.Fatalf("first attempt should fail after recording: %v %+v", err, mark)
	}
	users := func() (n int) {
		for _, m := range s.History() {
			if m.Role == "user" && m.Conteudo == "notice" {
				n++
			}
		}
		return n
	}
	if err := s.Send(ctx, out, cwd, "notice"); err != nil {
		t.Fatal(err)
	}
	if users() != 1 {
		t.Fatalf("notice appears %d times", users())
	}
	if last := requests()[2]; last[len(last)-1]["role"] != "tool" {
		t.Fatalf("the retry should continue from the history: %v", last[len(last)-1])
	}
	if err := s.Send(context.Background(), out, cwd, "other"); err != nil {
		t.Fatal(err)
	}
	if err := s.Send(ctx, out, cwd, "notice"); err != nil || users() != 2 {
		t.Fatalf("after another turn the prompt is appended again: %v, %d", err, users())
	}
	s.KeepPrompt("lost")
	h := s.History()
	if h[len(h)-1].Conteudo != "lost" {
		t.Fatal("KeepPrompt did not record")
	}
}
