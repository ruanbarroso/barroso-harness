package main

import (
	"context"
	"os"
	"strings"
	"sync"

	"github.com/ruanbarroso/barroso-harness/internal/acp"
	"github.com/ruanbarroso/barroso-harness/internal/config"
	"github.com/ruanbarroso/barroso-harness/internal/mcp"
	"github.com/ruanbarroso/barroso-harness/internal/runtime"
)

// clientMCP holds the MCP servers ACP clients declared for their sessions
// (mcpServers of session/new, load and resume). They live only in the session:
// unlike the configured ones they are never written to config.json.
type clientMCP struct {
	mu      sync.Mutex
	clients []*mcp.Cliente
}

// clientServers converts the ACP list, skipping names already configured (the
// session has those tools) and transports bh does not speak.
func clientServers(cfg config.Config, list []acp.MCPServer) (out []mcp.Servidor, warnings []string) {
	seen := map[string]bool{}
	for _, s := range cfg.MCPServidores {
		seen[strings.TrimSpace(s.Nome)] = true
	}
	pairs := func(l []acp.NameValue) map[string]string {
		m := map[string]string{}
		for _, p := range l {
			m[p.Name] = p.Value
		}
		return m
	}
	for _, s := range list {
		name := strings.TrimSpace(s.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		switch {
		case (s.Type == "" || s.Type == "stdio") && s.Command != "":
			out = append(out, mcp.Servidor{Nome: name, Tipo: "stdio", Command: s.Command, Args: s.Args, Env: pairs(s.Env)})
		case s.Type == "http" && s.URL != "":
			out = append(out, mcp.Servidor{Nome: name, Tipo: "http", URL: s.URL, Headers: pairs(s.Headers)})
		default:
			warnings = append(warnings, "MCP server \""+name+"\" of the client: unsupported or incomplete")
		}
	}
	return out, warnings
}

// attach connects the client's servers and adds their tools to the session. A
// failing server is a warning, as with the configured ones.
func (c *clientMCP) attach(turn acp.Turno, cfg config.Config, list []acp.MCPServer) {
	sess, ok := turn.(*runtime.Session)
	if !ok || len(list) == 0 {
		return
	}
	servers, warnings := clientServers(cfg, list)
	clients, failures := mcp.ConectarTodos(context.Background(), servers)
	for _, f := range failures {
		warnings = append(warnings, "MCP server \""+f.Nome+"\" of the client: "+f.Err.Error())
	}
	for _, cl := range clients {
		specs, err := cl.Ferramentas(context.Background())
		if err != nil {
			warnings = append(warnings, "MCP tools/list of a client server: "+err.Error())
			_ = cl.Fecha()
			continue
		}
		sess.Injetar(specs...)
		c.mu.Lock()
		c.clients = append(c.clients, cl)
		c.mu.Unlock()
	}
	for _, w := range warnings {
		os.Stderr.WriteString("warning: " + w + "\n")
	}
}

func (c *clientMCP) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cl := range c.clients {
		_ = cl.Fecha()
	}
	c.clients = nil
}
