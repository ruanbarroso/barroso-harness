package main

import (
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ruanbarroso/barroso-harness/internal/acp"
	"github.com/ruanbarroso/barroso-harness/internal/store"
	"github.com/ruanbarroso/barroso-harness/internal/tools"
)

// shutdownWait bounds how long a signal waits for the turns in flight.
const shutdownWait = 5 * time.Second

// handleSignals makes SIGTERM/SIGINT end `bh -acp` cleanly. Without it the
// process died on the spot and its background shell jobs lived on as orphans.
// The turns are stopped first, then the jobs are killed, and the database is
// closed after their end had time to be recorded. Sub-agents are left as they
// are: a reopened session reports them as interrupted.
func handleSignals(ag *acp.Agente, st *store.Store) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
			return
		case sig := <-ch:
			signal.Stop(ch) // a second signal kills at once
			os.Stderr.WriteString("acp: " + sig.String() + " received, shutting down\n")
			ag.Desligar(shutdownWait)
			tools.KillJobs()
			time.Sleep(200 * time.Millisecond) // job end callbacks
			if st != nil {
				_ = st.Fechar()
			}
			code := 1
			if s, ok := sig.(syscall.Signal); ok {
				code = 128 + int(s)
			}
			os.Exit(code)
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
	}
}
