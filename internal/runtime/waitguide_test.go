package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"

	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

func TestWaitingSectionIsPlatformSpecific(t *testing.T) {
	cases := map[string]struct{ has, lacks []string }{
		"linux":   {[]string{"sleep <seconds>", "date -d '18:00'", "tomorrow 18:00", "until <check>", "&, nohup, cron"}, []string{"powershell", "date -j", "Start-Process"}},
		"darwin":  {[]string{"sleep <seconds>", "date -j -f %H:%M 18:00", "date -j -v+1d", "until <check>"}, []string{"powershell", "date -d", "Start-Process"}},
		"windows": {[]string{"Start-Sleep <seconds>", "Get-Date '18:00'", "while (-not (<check>))", "Start-Process, start /b"}, []string{"date -d", "date -j", "until <check>", "nohup"}},
	}
	for goos, c := range cases {
		s := waitingSection(goos, true, true)
		for _, w := range append(c.has, "You CAN wait", "Never tell the user it is impossible", "END YOUR TURN", "starting with [shell]",
			"cannot call your tools", "Recurring", "only while this harness process runs", "[subagents]") {
			if !strings.Contains(s, w) {
				t.Errorf("%s lacks %q", goos, w)
			}
		}
		for _, n := range c.lacks {
			if strings.Contains(s, n) {
				t.Errorf("%s must not contain %q", goos, n)
			}
		}
		no := waitingSection(goos, false, false)
		for _, w := range []string{"cannot wake you later", `"waitSecs": 300`, "needs an interactive session"} {
			if !strings.Contains(no, w) {
				t.Errorf("%s (no wake) lacks %q", goos, w)
			}
		}
		for _, n := range []string{"You CAN wait", "END YOUR TURN", "subagents"} {
			if strings.Contains(no, n) {
				t.Errorf("%s (no wake) must not contain %q", goos, n)
			}
		}
	}
}

// backticked returns the commands quoted in the section.
func backticked(s string) []string {
	var out []string
	for i, part := range strings.Split(s, "`") {
		if i%2 == 1 {
			out = append(out, part)
		}
	}
	return out
}

// The Linux commands are run by bash with sleep replaced, so their date
// arithmetic is really evaluated. The macOS clock needs BSD date: only there.
func TestWaitingSectionCommandsRun(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("POSIX commands")
	}
	goos := "linux"
	if goruntime.GOOS == "darwin" {
		goos = "darwin"
	}
	ran := 0
	for _, cmd := range backticked(waitingSection(goos, true, false)) {
		cmd = strings.NewReplacer("<seconds>", "5", "<check>", "test -d .", "<what to do and why>", "go", "<what to do>", "go").Replace(cmd)
		if strings.HasPrefix(cmd, "date ") {
			cmd = "echo NEXT: $(" + cmd + ")"
		}
		scripts := []string{cmd}
		if strings.Contains(cmd, "'18:00'") {
			scripts = append(scripts, strings.ReplaceAll(cmd, "'18:00'", "'tomorrow 18:00'"))
		}
		for _, script := range scripts {
			c := exec.Command("bash", "-c", "sleep() { [ $# = 1 ] && [[ $1 =~ ^-?[0-9]+$ ]] || exit 9; }; "+script)
			c.Dir = t.TempDir()
			out, err := c.CombinedOutput()
			if err != nil || !strings.HasPrefix(string(out), "NEXT: ") {
				t.Errorf("%q: %v %q", script, err, out)
			}
			ran++
		}
	}
	if ran < 3 {
		t.Fatalf("ran only %d commands", ran)
	}
}

// The Windows commands, when a PowerShell is installed, with Start-Sleep replaced.
func TestWaitingSectionPowerShellRuns(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not installed")
	}
	ran := 0
	for _, cmd := range backticked(waitingSection("windows", true, false)) {
		script, ok := strings.CutPrefix(cmd, `powershell -NoProfile -Command "`)
		if !ok {
			continue
		}
		script = strings.NewReplacer("<seconds>", "5", "<check>", "Test-Path .", "<what to do and why>", "go", "<what to do>", "go").
			Replace(strings.TrimSuffix(script, `"`))
		for _, at := range []string{"'00:00'", "'23:59'"} { // already passed / still ahead
			s := strings.ReplaceAll(script, "'18:00'", at)
			c := exec.Command(pwsh, "-NoProfile", "-Command", "function Start-Sleep($s) { if ($s -lt 0) { throw 'negative' } }; "+s)
			c.Dir = t.TempDir()
			c.Env = append(os.Environ(), "NO_COLOR=1")
			out, err := c.CombinedOutput()
			if err != nil || !strings.HasPrefix(string(out), "NEXT: ") {
				t.Errorf("%q: %v %q", s, err, out)
			}
			ran++
		}
	}
	if ran != 6 {
		t.Fatalf("ran %d commands", ran)
	}
}

// promptProvider answers in plain text and keeps the system prompts.
func promptProvider(t *testing.T) (*httptest.Server, func() string) {
	var mu sync.Mutex
	system := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var v struct {
			Messages []struct{ Role, Content string }
		}
		_ = json.Unmarshal(body, &v)
		mu.Lock()
		if len(v.Messages) > 0 {
			system = v.Messages[0].Content
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	return srv, func() string { mu.Lock(); defer mu.Unlock(); return system }
}

// The prompt promises a wake-up only when a host is registered to do it.
func TestSystemPromptMatchesWhetherTheSessionWakes(t *testing.T) {
	woken := tools.NewJobSet()
	woken.AoTerminar(func() {})
	for name, c := range map[string]struct {
		jobs  *tools.JobSet
		wakes bool
	}{"host": {woken, true}, "no host": {tools.NewJobSet(), false}, "no set": {nil, false}} {
		srv, system := promptProvider(t)
		s := NewSession(chatTestConfig(srv.URL, "fake", "k"))
		s.DefinirJobs(c.jobs)
		if err := s.Send(context.Background(), RendererDe(io.Discard), t.TempDir(), "hi"); err != nil {
			t.Fatal(err)
		}
		p := system()
		if got := strings.Contains(p, "You CAN wait"); got != c.wakes {
			t.Errorf("%s: wake promise = %v", name, got)
		}
		if got := strings.Contains(p, "cannot wake you later"); got == c.wakes {
			t.Errorf("%s: no-wake text = %v", name, got)
		}
		if !strings.Contains(p, "including waiting, scheduled and monitoring tasks") {
			t.Errorf("%s: identity line", name)
		}
		if strings.Index(p, "## Waiting") > strings.Index(p, "## Progress updates") {
			t.Errorf("%s: section order", name)
		}
	}
}
