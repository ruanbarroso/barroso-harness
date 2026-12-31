package tools

// Every text the model reads about waiting, scheduling and background jobs.
// Written for the weakest model that may run here: one rule (start a
// background job, end the turn), examples that work when copied, and only the
// syntax of the platform in use.

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// shellDescription is the shell tool's description for the platform goos.
func shellDescription(goos string) string {
	wait := `{"command": "sleep 600; echo 'NEXT: check the deploy and tell the user'", "background": true}`
	until := `{"command": "until test -f done.txt; do sleep 30; done; echo 'NEXT: read done.txt'", "background": true}`
	detach := "&, nohup or setsid"
	if goos == "windows" {
		wait = `{"command": "powershell -NoProfile -Command \"Start-Sleep 600; 'NEXT: check the deploy and tell the user'\"", "background": true}`
		until = `{"command": "powershell -NoProfile -Command \"while(-not (Test-Path done.txt)){Start-Sleep 30}; 'NEXT: read done.txt'\"", "background": true}`
		detach = "Start-Process or start /b"
	}
	return "Run a shell command and return its output (stdout+stderr merged, with exit_code).\n\n" +
		"WAIT / SCHEDULE / WATCH / BACKGROUND: pass \"background\": true. The call returns at once with a jobID, and when the command EXITS " +
		"you are woken by a new message starting with [shell] that carries its output. So: start it, tell the user what you are waiting for, " +
		"and END YOUR TURN. (Unless the result says this run cannot wake you.)\n" +
		"- Wait 10 minutes: " + wait + "\n" +
		"- Wait until something happens: " + until + "\n" +
		"- Repeat every N: each time you are woken, do the work, then start the same timer again before ending the turn.\n" +
		"Never detach with " + detach + ": a detached process never wakes you.\n\n" +
		"FOREGROUND (default): for commands you need the result of now (builds, tests, git). After 60 s without a \"timeout\" it moves to " +
		"the background by itself. A command not started with \"background\": true is killed if it prints nothing for 5 minutes. " +
		"\"timeout\" is in MILLISECONDS (600000 = 10 min); setting it keeps the call blocking until the command ends or the timeout kills it.\n\n" +
		"Prefer the grep, glob, read and edit tools over shell for searching, reading and changing files. Quote paths that contain spaces. " +
		"No approval prompt: commands run immediately. " + shellNote(goos)
}

const shellOutputDescription = "Look at a background job: returns its output so far, or its exit_code if it ended. Without jobID, lists the jobs. " +
	"It BLOCKS your turn up to waitSecs (default 60, max 300; 0 = just look), and the user's messages wait meanwhile. " +
	"Do NOT use it to wait for a timer or watcher: end your turn and you will be woken by a [shell] message. " +
	"(Only when the shell result said this run cannot wake you, wait here.)"

const shellKillDescription = "Stops a background job (jobID as returned by shell, e.g. \"job-1\") and its child processes, and returns its final output. " +
	"Use it to cancel a timer, watcher or recurring loop."

// shellNote describes the shell the shell tool uses on the platform goos.
func shellNote(goos string) string {
	if goos == "windows" {
		return "On this machine (Windows) the command runs via `cmd /C`: use cmd.exe syntax (dir, type, set, &&, double quotes), " +
			"or `powershell -NoProfile -Command \"...\"` for PowerShell; POSIX tools like grep/sed/ls may not exist."
	}
	return "The command runs via `bash -c`."
}

// jobGuidance says what to do about a job that is still running. There is one
// rule per situation: end the turn when the harness can wake the model, wait
// here when it cannot.
func jobGuidance(id string, wakes bool) string {
	if wakes {
		return fmt.Sprintf("You will be woken by a new [shell] message when it exits. If your next step needs that result, "+
			"reply to the user now and END YOUR TURN. Do not call shell_output to wait. (shell_kill {\"jobID\":%q} stops it.)", id)
	}
	return fmt.Sprintf("THIS RUN CANNOT WAKE YOU: if you end your turn the job is killed or forgotten. Wait for it now with "+
		"shell_output {\"jobID\":%q,\"waitSecs\":%d}, repeating until it finishes. If the user asked you to wait or schedule something "+
		"beyond this run, tell them it needs an interactive session.", id, int(maxOutputWait/time.Second))
}

// durText writes a limit the way a person reads it ("60s", "5 minutes").
func durText(d time.Duration) string {
	switch {
	case d >= 2*time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%d minutes", d/time.Minute)
	case d >= time.Second && d%time.Second == 0:
		return fmt.Sprintf("%ds", d/time.Second)
	}
	return d.String()
}

// silenceHint follows every "killed for silence" note.
const silenceHint = " If this was a wait/timer/watcher, run the same command again with \"background\": true (those are never killed for silence)."

var detachPattern = regexp.MustCompile(`(^|[^&])&\s*$|(?i:\bnohup\s|\bsetsid\s|\bStart-Process\b|\bstart\s+/b\b)`)

// detachNote is appended to the result of a command that detaches a process:
// a hint, never a block.
func detachNote(command string) string {
	if !detachPattern.MatchString(strings.TrimSpace(command)) {
		return ""
	}
	return "\nNOTE: a detached process never wakes you. If you need to be woken, run it without detaching, with \"background\": true."
}
