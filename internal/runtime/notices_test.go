package runtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/dealer"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// A long watch produces one notice per cycle: they are not the user's requests
// and must not push them out of the working facts.
func TestHarnessNoticesAreNotUserRequests(t *testing.T) {
	h := []dealer.Mensagem{
		{Role: "user", Conteudo: "watch the group"},
		{Role: "user", Conteudo: "IMPORTANT: never reply in the group"},
	}
	for i := 0; i < 40; i++ {
		h = append(h, dealer.Mensagem{Role: "user", Conteudo: tools.AvisoJobs([]tools.JobFim{{ID: fmt.Sprintf("job-%d", i), Command: "sleep 60"}}, 0)})
		h = append(h, dealer.Mensagem{Role: "user", Conteudo: "[subagents] Sub-agents finished:\n\n## t1 completed (1s)\nx\n\nNo sub-agents running now.\n"})
	}
	h = append(h,
		dealer.Mensagem{Role: "user", Conteudo: "[subagents] Sub-agents finished:\n\n## t2 completed (1s)\n---\ny\n\nNo sub-agents running now.\n\n---\nnow summarize it"},
		dealer.Mensagem{Role: "user", Conteudo: "[subagents] Sub-agents finished:\n\n## t3 completed (1s)\ny\n\n1 sub-agent(s) still running; their results will arrive the same way.\n\n---\nand stop\n---\nafter that"},
		dealer.Mensagem{Role: "user", Conteudo: tools.AvisoJobsPerdidos([]tools.LostJob{{ID: "job-1", Command: "x"}})},
	)
	a := newAppendix()
	a.collect(h)
	want := []string{"watch the group", "IMPORTANT: never reply in the group", "now summarize it", "and stop --- after that"}
	if strings.Join(a.users, "|") != strings.Join(want, "|") {
		t.Fatalf("users = %q", a.users)
	}
}

func TestOldFactsListingNoticesAreCleaned(t *testing.T) {
	a := newAppendix()
	a.parseFacts(factsHeader + "\n- user asked: fix it\n- user asked: [shell] Background jobs finished: ## job-1 exit 0\n" +
		"- user asked: [subagents] Sub-agents finished: ## t1\n- read a.go\n")
	if len(a.users) != 1 || a.users[0] != "fix it" || len(a.files) != 1 {
		t.Fatalf("%q %q", a.users, a.files)
	}
}
