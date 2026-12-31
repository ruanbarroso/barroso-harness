package runtime

// waitingSection is the system prompt's section on waiting, scheduling and
// background work, in the syntax of the platform goos. wakes says whether this
// session is woken when a background job ends; it must not promise what will
// not happen (-p, sub-agents, the line REPL). spawns adds the line about
// sub-agent notices.
func waitingSection(goos string, wakes, spawns bool) string {
	subagents := ""
	if spawns {
		subagents = "Messages starting with [subagents] are results of your sub-agents, also from the harness.\n"
	}
	const header = "\n## Waiting, scheduling, watching and background work\n"
	if !wakes {
		return header +
			"This run cannot wake you later. To wait, run the command in the foreground if it takes less than 5 minutes; " +
			"for a longer wait start it with shell \"background\": true and call shell_output with \"waitSecs\": 300 again and again " +
			"until it ends, in this same turn. Never end your turn while you still need a shell job. You cannot schedule or watch " +
			"anything beyond this run: if the user asks for that, say it needs an interactive session.\n" +
			"Messages starting with [shell] come from the harness, not the user.\n" + subagents
	}
	timer := "`sleep <seconds>; echo 'NEXT: <what to do and why>'`"
	clock := "`sleep $(( $(date -d '18:00' +%s) - $(date +%s) )); echo 'NEXT: <what to do>'` (use 'tomorrow 18:00' if it already passed today)"
	loop := "`until <check>; do sleep 30; done; echo 'NEXT: <what to do>'`"
	detach := "&, nohup, cron"
	switch goos {
	case "darwin":
		clock = "`sleep $(( $(date -j -f %H:%M 18:00 +%s) - $(date +%s) )); echo 'NEXT: <what to do>'` " +
			"(if it already passed today use `date -j -v+1d -f %H:%M 18:00 +%s`)"
	case "windows":
		timer = "`powershell -NoProfile -Command \"Start-Sleep <seconds>; 'NEXT: <what to do and why>'\"`"
		clock = "`powershell -NoProfile -Command \"$t = Get-Date '18:00'; if ($t -lt (Get-Date)) { $t = $t.AddDays(1) }; " +
			"Start-Sleep ([int]($t - (Get-Date)).TotalSeconds); 'NEXT: <what to do>'\"`"
		loop = "`powershell -NoProfile -Command \"while (-not (<check>)) { Start-Sleep 30 }; 'NEXT: <what to do>'\"`"
		detach = "Start-Process, start /b, schtasks"
	}
	return header +
		"You CAN wait, run things on a schedule and watch for events. Never tell the user it is impossible. The mechanism is shell with " +
		"\"background\": true: when the command exits, the harness wakes you with a new message starting with [shell]. That message comes " +
		"from the harness, not the user. Do the next step it was started for.\n" +
		"- Wait a while: run in the background " + timer + ", tell the user, END YOUR TURN.\n" +
		"- At a clock time: sleep until it: " + clock + ".\n" +
		"- Recurring (\"every N\", \"forever\"): after each wake do the work, then start the timer again before ending the turn. " +
		"Stop only when the user says so or a limit they gave is reached (shell_kill cancels).\n" +
		"- Watch something the shell can check: a loop that EXITS when it happens (" + loop + "), then start it again if the watch should continue.\n" +
		"- Watch something only a tool can see (chat messages, MCP or browser tools): a shell script cannot call your tools. " +
		"Start a timer; when woken, call the tool, compare with the last item you saw, act, start the timer again. " +
		"Put the last seen id or time in the echo text.\n" +
		"- Do not use " + detach + ", a sub-agent or a change to a tool/connector as a way to be woken: none of them wakes you.\n" +
		"- Timers live only while this harness process runs; tell the user so for long waits.\n" +
		subagents
}
