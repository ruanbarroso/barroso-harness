package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// descriptionExamples returns the JSON calls shown in the shell description.
func descriptionExamples(t *testing.T, goos string) []string {
	t.Helper()
	var out []string
	for _, l := range strings.Split(shellDescription(goos), "\n") {
		i := strings.Index(l, `{"command"`)
		if i < 0 {
			continue
		}
		var c struct {
			Command    string
			Background bool
		}
		if err := json.Unmarshal([]byte(l[i:]), &c); err != nil {
			t.Fatalf("%s example is not valid JSON: %v\n%s", goos, err, l)
		}
		if !c.Background {
			t.Fatalf("%s example without background: %s", goos, l)
		}
		out = append(out, c.Command)
	}
	if len(out) != 2 {
		t.Fatalf("%s: want 2 examples, got %d", goos, len(out))
	}
	return out
}

func TestShellDescriptionIsPlatformSpecific(t *testing.T) {
	cases := map[string]struct{ has, lacks []string }{
		"linux":   {[]string{"sleep 600", "until test -f done.txt", "nohup or setsid", "bash -c"}, []string{"powershell", "Start-Process", "cmd /C"}},
		"darwin":  {[]string{"sleep 600", "until test -f done.txt", "nohup or setsid", "bash -c"}, []string{"powershell", "Start-Process", "cmd /C"}},
		"windows": {[]string{"Start-Sleep 600", "Test-Path done.txt", "Start-Process or start /b", "cmd /C"}, []string{"sleep 600;", "until test", "nohup", "bash -c"}},
	}
	for goos, c := range cases {
		d := shellDescription(goos)
		for _, want := range append(c.has, `"background": true`, "END YOUR TURN", "MILLISECONDS", "cannot wake") {
			if !strings.Contains(d, want) {
				t.Errorf("%s description lacks %q", goos, want)
			}
		}
		for _, never := range append(c.lacks, "retry limit") {
			if strings.Contains(d, never) {
				t.Errorf("%s description must not contain %q", goos, never)
			}
		}
		descriptionExamples(t, goos)
	}
}

// The POSIX examples are run as written, with the waits shortened.
func TestShellDescriptionExamplesRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX examples")
	}
	for _, goos := range []string{"linux", "darwin"} {
		for _, cmd := range descriptionExamples(t, goos) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "done.txt"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			short := strings.NewReplacer("sleep 600", "sleep 0.1", "sleep 30", "sleep 0.1").Replace(cmd)
			c := exec.Command("bash", "-c", short)
			c.Dir = dir
			out, err := c.CombinedOutput()
			if err != nil || !strings.HasPrefix(string(out), "NEXT: ") {
				t.Errorf("%q: %v %q", short, err, out)
			}
		}
	}
}

// The Windows examples are run by PowerShell when one is installed.
func TestShellDescriptionPowerShellExamplesParse(t *testing.T) {
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("pwsh not installed")
	}
	for _, cmd := range descriptionExamples(t, "windows") {
		script := regexp.MustCompile(`-Command "(.*)"$`).FindStringSubmatch(cmd)
		if script == nil {
			t.Fatalf("unexpected shape: %s", cmd)
		}
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, "done.txt"), nil, 0o644)
		c := exec.Command(pwsh, "-NoProfile", "-Command", "function Start-Sleep {}; "+script[1])
		c.Dir = dir
		out, err := c.CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "NEXT: ") {
			t.Errorf("%q: %v %q", script[1], err, out)
		}
	}
}

func shellCall(ctx context.Context, spec Spec, args string) (string, error) {
	return spec.Exec(ctx, "", json.RawMessage(args))
}

func TestShellArgumentsAreConverted(t *testing.T) {
	t.Cleanup(KillJobs)
	for _, args := range []string{
		`{"command":"echo ok","timeout":"600000","background":"false"}`,
		`{"command":"echo ok","timeout":600000.0,"background":0}`,
		`{"command":"echo ok","timeout":"","background":null,"workdir":""}`,
	} {
		out, err := shellCall(context.Background(), specTerminalRun(), args)
		if err != nil || !strings.HasPrefix(out, "exit_code: 0") {
			t.Errorf("%s: %v %q", args, err, out)
		}
	}
	for _, args := range []string{
		`{"command":"echo ok","background":"true"}`,
		`{"command":"echo ok","background":"True"}`,
		`{"command":"echo ok","run_in_background":true}`,
		`{"command":"echo ok","run_in_background":"true","background":null}`,
	} {
		out, err := shellCall(context.Background(), specTerminalRun(), args)
		if err != nil || !strings.HasPrefix(out, "status: running as job-") {
			t.Errorf("%s: %v %q", args, err, out)
			continue
		}
		id := regexp.MustCompile(`job-\d+`).FindString(out)
		got, err := shellCall(context.Background(), specTerminalOutput(), `{"jobID":"`+id+`","waitSecs":"60"}`)
		if err != nil || !strings.Contains(got, id+" finished") {
			t.Errorf("string waitSecs: %v %q", err, got)
		}
	}
}

func TestShellArgumentsAreRefused(t *testing.T) {
	t.Cleanup(KillJobs)
	run, out, kill := specTerminalRun(), specTerminalOutput(), specTerminalKill()
	cases := []struct {
		spec Spec
		args string
		want []string
	}{
		{run, `{"command":"echo x","cwd":"/tmp"}`, []string{`shell does not accept "cwd"`, "You sent: command, cwd", "command, workdir, timeout, background", "Call shell again"}},
		{run, `{"command":"echo x","timeout":600}`, []string{"MILLISECONDS", "600 means 0.6 s", "600000"}},
		{run, `{"command":"echo x","timeout":"999"}`, []string{"MILLISECONDS"}},
		{run, `{"command":"echo x","timeout":"soon"}`, []string{`"timeout" must be a number`}},
		{run, `{"command":"echo x","background":"yes please"}`, []string{`"background" must be true or false`}},
		{run, `{"command":"echo x","background":2}`, []string{`"background" must be true or false`}},
		{run, `{"command":"  "}`, []string{"empty command"}},
		{run, `[1]`, []string{"invalid input"}},
		{out, `{"job_id":"job-1"}`, []string{`shell_output does not accept "job_id"`, "jobID, waitSecs"}},
		{out, `{"waitSecs":"a"}`, []string{`"waitSecs" must be a number`}},
		{out, `{"jobID":"job-999999"}`, []string{`unknown job "job-999999"`, "no arguments to list", "start it again"}},
		{kill, `{"jobID":"job-999999"}`, []string{`unknown job "job-999999"`, "start it again"}},
		{kill, `{"jobID":"job-1","force":true}`, []string{`shell_kill does not accept "force"`}},
	}
	for _, c := range cases {
		_, err := shellCall(context.Background(), c.spec, c.args)
		if err == nil {
			t.Errorf("%s %s: no error", c.spec.Name, c.args)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s %s: error lacks %q: %v", c.spec.Name, c.args, w, err)
			}
		}
	}
}

func TestAutoBackgroundWarnsAboutSilenceKill(t *testing.T) {
	shrinkJobs(t)
	autoBackground, inactivityTimeout = 300*time.Millisecond, 5*time.Minute
	out := runTerm(t, context.Background(), map[string]any{"command": sleepCmd(30)})
	for _, w := range []string{"moved to the background after 300ms", "WARNING", "not started with background:true",
		"nothing for 5 minutes", "shell_kill it and start it again", `"background": true`} {
		if !strings.Contains(out, w) {
			t.Errorf("lacks %q:\n%s", w, out)
		}
	}
	inactivityTimeout = 0
	if s := autoBackgroundNote(); strings.Contains(s, "WARNING") {
		t.Errorf("no silence bound, no warning: %s", s)
	}
}

func TestSilenceKillSuggestsBackground(t *testing.T) {
	shrinkJobs(t)
	autoBackground, inactivityTimeout = time.Hour, 500*time.Millisecond
	fg := runTerm(t, context.Background(), map[string]any{"command": sleepCmd(30)})

	autoBackground, inactivityTimeout = 100*time.Millisecond, time.Second
	first := runTerm(t, context.Background(), map[string]any{"command": sleepCmd(30)})
	id := regexp.MustCompile(`job-\d+`).FindString(first)
	bg, err := shellCall(context.Background(), specTerminalOutput(), `{"jobID":"`+id+`","waitSecs":20}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{fg, bg} {
		if !strings.Contains(out, "exit_code: 124") || !strings.Contains(out, "was a wait/timer/watcher") || !strings.Contains(out, `"background": true`) {
			t.Errorf("kill note:\n%s", out)
		}
	}
}

func TestBackgroundTimeoutKills(t *testing.T) {
	shrinkJobs(t)
	old := minTimeoutMs
	t.Cleanup(func() { minTimeoutMs = old })
	minTimeoutMs = 1
	s := NewJobSet()
	s.AoTerminar(func() {})
	ctx := WithJobSet(context.Background(), s)

	out := runTerm(t, ctx, map[string]any{"command": sleepCmd(30), "background": true, "timeout": 300})
	if !strings.Contains(out, "killed after 300ms (timeout)") {
		t.Errorf("status must state the deadline:\n%s", out)
	}
	fins := waitNotice(t, s)
	if fins[0].Exit != 124 && runtime.GOOS != "windows" || !strings.Contains(fins[0].Note, "timed out after 300ms") {
		t.Fatalf("%+v", fins[0])
	}

	// A job that ends in time is not marked as timed out.
	runTerm(t, ctx, map[string]any{"command": "echo quick", "background": true, "timeout": 20000})
	if f := waitNotice(t, s)[0]; f.Exit != 0 || f.Note != "" {
		t.Fatalf("%+v", f)
	}
}

func waitNotice(t *testing.T, s *JobSet) []JobFim {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if f := s.Terminadas(); len(f) > 0 {
			return f
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no notice")
	return nil
}

// One session cannot see, consume or stop another's job: its owner would
// never be told.
func TestJobsBelongToTheirSession(t *testing.T) {
	shrinkJobs(t)
	mine, theirs := NewJobSet(), NewJobSet()
	mine.AoTerminar(func() {})
	ctx := WithJobSet(context.Background(), mine)
	out := runTerm(t, ctx, map[string]any{"command": sleepCmd(1), "background": true})
	id := regexp.MustCompile(`job-\d+`).FindString(out)
	for name, other := range map[string]context.Context{
		"another set": WithJobSet(context.Background(), theirs),
		"no set":      context.Background(),
	} {
		for _, spec := range []Spec{specTerminalOutput(), specTerminalKill()} {
			if _, err := shellCall(other, spec, `{"jobID":"`+id+`"}`); err == nil || !strings.Contains(err.Error(), "unknown job") {
				t.Errorf("%s: %s reached the job: %v", name, spec.Name, err)
			}
		}
		if list, _ := shellCall(other, specTerminalOutput(), `{}`); strings.Contains(list, id+" ") {
			t.Errorf("%s: job listed:\n%s", name, list)
		}
	}
	if list, _ := shellCall(ctx, specTerminalOutput(), `{}`); !strings.Contains(list, id+"  running") {
		t.Errorf("owner does not see its job:\n%s", list)
	}
	if f := waitNotice(t, mine); f[0].ID != id || f[0].Exit != 0 {
		t.Fatalf("owner notice: %+v", f)
	}
}

// The list and the notice give a killed job the same exit code.
func TestListUsesTheNoticeExitCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("taskkill reports its own exit code")
	}
	shrinkJobs(t)
	s := NewJobSet()
	s.AoTerminar(func() {})
	ctx := WithJobSet(context.Background(), s)
	out := runTerm(t, ctx, map[string]any{"command": sleepCmd(30), "background": true})
	s.Parar(regexp.MustCompile(`job-\d+`).FindString(out))
	if f := waitNotice(t, s); f[0].Exit != 124 {
		t.Fatalf("%+v", f)
	}
	if list, _ := shellCall(ctx, specTerminalOutput(), `{}`); !strings.Contains(list, "finished (exit 124)") {
		t.Errorf("list:\n%s", list)
	}
}

func TestDetachedCommandsGetANote(t *testing.T) {
	for _, c := range []string{
		"nohup sleep 2 >/dev/null 2>&1 &", "server &", "setsid ./run.sh", "nohup ./x > log",
		`powershell -Command "Start-Process app.exe"`, "start /b server.exe", "START /B x",
	} {
		if detachNote(c) == "" {
			t.Errorf("no note for %q", c)
		}
	}
	for _, c := range []string{"make && make test", "a &&", "cat nohup.out", "echo x 2>&1", "grep 'a&b' f", "start build", "echo ok"} {
		if detachNote(c) != "" {
			t.Errorf("note for %q", c)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	t.Cleanup(KillJobs)
	for _, args := range []map[string]any{
		{"command": "nohup true >/dev/null 2>&1 &"},
		{"command": "nohup true >/dev/null 2>&1 &", "background": true},
	} {
		if out := runTerm(t, context.Background(), args); !strings.Contains(out, "a detached process never wakes you") {
			t.Errorf("%v:\n%s", args, out)
		}
	}
}

func TestAcordaNeedsAHost(t *testing.T) {
	var none *JobSet
	s := NewJobSet()
	if none.Acorda() || s.Acorda() {
		t.Fatal("nothing registered: cannot wake")
	}
	s.AoTerminar(func() {})
	if !s.Acorda() {
		t.Fatal("registered host wakes")
	}
	s.AoTerminar(nil)
	if s.Acorda() {
		t.Fatal("host removed")
	}
}

// ── lost jobs ────────────────────────────────────────────────────────────

type memLog struct {
	mu   sync.Mutex
	recs []JobRecord
}

func (m *memLog) open() Journal {
	return func(kind string, p map[string]any) {
		b, _ := json.Marshal(p)
		m.mu.Lock()
		m.recs = append(m.recs, JobRecord{Kind: kind, Payload: string(b)})
		m.mu.Unlock()
	}
}

func (m *memLog) all() []JobRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]JobRecord(nil), m.recs...)
}

func restart(t *testing.T) {
	t.Helper()
	old := processID
	t.Cleanup(func() { processID = old })
	processID = old + "-restarted"
}

func TestJobsLostInARestart(t *testing.T) {
	shrinkJobs(t)
	log := &memLog{}
	s := NewJobSet()
	s.SetJournal(log.open)
	s.AoTerminar(func() {})
	ctx := WithJobSet(context.Background(), s)

	runTerm(t, ctx, map[string]any{"command": "echo delivered", "background": true})
	waitNotice(t, s) // delivered by notice
	out := runTerm(t, ctx, map[string]any{"command": "echo read", "background": true})
	readID := regexp.MustCompile(`job-\d+`).FindString(out)
	if _, err := shellCall(ctx, specTerminalOutput(), `{"jobID":"`+readID+`"}`); err != nil {
		t.Fatal(err) // delivered by shell_output
	}
	out = runTerm(t, ctx, map[string]any{"command": sleepCmd(30), "background": true})
	running := regexp.MustCompile(`job-\d+`).FindString(out)
	runTerm(t, ctx, map[string]any{"command": "echo foreground"}) // not recorded

	if lost := LostJobs(log.all()); len(lost) != 0 {
		t.Fatalf("this process still has its jobs: %+v", lost)
	}
	KillJobs() // shutdown: no notice, no end record
	time.Sleep(100 * time.Millisecond)
	if f := s.Terminadas(); len(f) != 0 {
		t.Fatalf("shutdown produced a notice: %+v", f)
	}
	restart(t)
	lost := LostJobs(log.all())
	if len(lost) != 1 || lost[0].ID != running || lost[0].Command != sleepCmd(30) {
		t.Fatalf("lost = %+v, want %s", lost, running)
	}
	text := AvisoJobsPerdidos(lost)
	for _, w := range []string{"[shell] Background jobs finished: lost", "## " + running + " lost", sleepCmd(30), `"background": true`} {
		if !strings.Contains(text, w) {
			t.Errorf("notice lacks %q:\n%s", w, text)
		}
	}
}

func TestLostJobsReservesIDsAndSkipsGarbage(t *testing.T) {
	n := jobSeq.Load() + 100
	recs := []JobRecord{
		{JobStartedEvent, "not json"},
		{JobStartedEvent, `{"id":"job-1"}`}, // no key
		{JobStartedEvent, fmt.Sprintf(`{"key":"old/a","id":"job-%d","command":"x"}`, n)},
		{JobEndedEvent, `{"key":"old/a"}`},
	}
	if lost := LostJobs(recs); len(lost) != 0 {
		t.Fatalf("%+v", lost)
	}
	t.Cleanup(KillJobs)
	out := runTerm(t, context.Background(), map[string]any{"command": "echo x", "background": true})
	if want := fmt.Sprintf("job-%d ", n+1); !strings.Contains(out, want) {
		t.Fatalf("new job reused a recorded name, want %s:\n%s", want, out)
	}
}

// A session without a log records nothing and still notifies.
func TestJournalMayBeAbsent(t *testing.T) {
	t.Cleanup(KillJobs)
	s := NewJobSet()
	s.SetJournal(func() Journal { return nil })
	s.AoTerminar(func() {})
	runTerm(t, WithJobSet(context.Background(), s), map[string]any{"command": "echo x", "background": true})
	waitNotice(t, s)
}
