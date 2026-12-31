package tools

// Jobs live in the memory of one process. So that a restart does not leave the
// model waiting for a timer that no longer exists, the session log records
// when a background job starts and when the model is told it ended; on resume,
// the ones without an end are reported as lost.

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Kinds of the session log records of background jobs.
const (
	JobStartedEvent = "shell_job_started"
	JobEndedEvent   = "shell_job_ended"
)

// processID tells this process's job records from an earlier one's. A variable
// so tests can simulate a restart.
var processID = fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())

// Journal appends one record to a session log.
type Journal func(kind string, payload map[string]any)

// SetJournal registers where the set's background jobs are recorded. open is
// called as each job starts, so the end goes to the same log as the start even
// if the host has switched sessions since; it may return nil (not persisted).
func (s *JobSet) SetJournal(open func() Journal) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.journal = open
	s.mu.Unlock()
}

func (j *job) journalStart() {
	j.set.mu.Lock()
	open := j.set.journal
	j.set.mu.Unlock()
	if open == nil {
		return
	}
	rec := open()
	if rec == nil {
		return
	}
	key := processID + "/" + j.id
	rec(JobStartedEvent, map[string]any{"key": key, "id": j.id, "command": j.command})
	j.mu.Lock()
	j.journal, j.key = rec, key
	j.mu.Unlock()
}

// journalEnd records, once, that the model got the job's result.
func (j *job) journalEnd() {
	j.mu.Lock()
	rec, key := j.journal, j.key
	j.journal = nil
	j.mu.Unlock()
	if rec != nil {
		rec(JobEndedEvent, map[string]any{"key": key})
	}
}

// JobRecord is one job record read back from a session log.
type JobRecord struct{ Kind, Payload string }

// LostJob is a background job an earlier process started and never reported.
type LostJob struct{ Key, ID, Command string }

var reJobID = regexp.MustCompile(`^job-(\d+)$`)

// LostJobs returns, in start order, the jobs of records that this process
// cannot report. It also moves the job counter past every recorded id, so a new
// job never takes the name of one the model remembers.
func LostJobs(records []JobRecord) []LostJob {
	var started []LostJob
	ended := map[string]bool{}
	for _, r := range records {
		var p struct{ Key, ID, Command string }
		if json.Unmarshal([]byte(r.Payload), &p) != nil || p.Key == "" {
			continue
		}
		switch r.Kind {
		case JobEndedEvent:
			ended[p.Key] = true
		case JobStartedEvent:
			started = append(started, LostJob{Key: p.Key, ID: p.ID, Command: p.Command})
			if m := reJobID.FindStringSubmatch(p.ID); m != nil {
				n, _ := strconv.ParseInt(m[1], 10, 64)
				reserveJobSeq(n)
			}
		}
	}
	var lost []LostJob
	for _, j := range started {
		if !ended[j.Key] && !strings.HasPrefix(j.Key, processID+"/") {
			lost = append(lost, j)
		}
	}
	return lost
}

func reserveJobSeq(n int64) {
	for {
		cur := jobSeq.Load()
		if cur >= n || jobSeq.CompareAndSwap(cur, n) {
			return
		}
	}
}

// AvisoJobsPerdidos tells the model which background jobs a restart took. It
// starts like AvisoJobs, so screens and titles treat it as a harness notice.
func AvisoJobsPerdidos(lost []LostJob) string {
	var sb strings.Builder
	sb.WriteString("[shell] Background jobs finished: lost in a harness restart (their results never reached you).\n")
	for _, j := range lost {
		fmt.Fprintf(&sb, "\n## %s lost\ncommand: %s\n", j.ID, j.Command)
	}
	sb.WriteString("\nNothing will wake you for these jobs. If one is still needed (timer, watcher, server), " +
		"check that the old process is not still running, start it again with \"background\": true and tell the user.\n")
	return sb.String()
}
