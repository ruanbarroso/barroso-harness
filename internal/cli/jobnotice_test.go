package cli

import (
	"io"
	"strings"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/dealer"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// A background-job notice is not user speech: it never names the session.
func TestSessionTitleIgnoresShellNotice(t *testing.T) {
	h := []dealer.Mensagem{
		{Role: "user", Conteudo: "[shell] Background jobs finished:\n\n## job-1 exit 0 (1s)\n"},
		{Role: "user", Conteudo: "fix the parser"},
	}
	if got := sessionTitle(h); got != "fix the parser" {
		t.Fatalf("title = %q", got)
	}
}

// The notice of jobs lost in a restart gets one row per job.
func TestLostJobNoticeRows(t *testing.T) {
	s := newScreen(io.Discard)
	s.AvisoSubagentes(tools.AvisoJobsPerdidos([]tools.LostJob{{ID: "job-3", Command: "sleep 60"}, {ID: "job-4", Command: "x"}}))
	got := strings.Join(s.lines, "\n")
	for _, w := range []string{"background job job-3 lost in a restart", "background job job-4 lost in a restart"} {
		if !strings.Contains(got, w) {
			t.Errorf("lacks %q:\n%s", w, got)
		}
	}
	if strings.Contains(got, "sub-agents finished") {
		t.Errorf("drawn as a sub-agent notice:\n%s", got)
	}
}
