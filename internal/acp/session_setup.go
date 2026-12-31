package acp

import "strings"

// SessionSetup is what the client asked of a session on session/new, load or
// resume.
type SessionSetup struct {
	CWD        string
	MCPServers []MCPServer
}

// NameValue is an entry of the env and headers lists of an MCP server.
type NameValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// MCPServer is an entry of mcpServers: stdio (command, args, env), which has no
// type, or type "http" (url, headers).
type MCPServer struct {
	Type    string      `json:"type"`
	Name    string      `json:"name"`
	Command string      `json:"command"`
	Args    []string    `json:"args"`
	Env     []NameValue `json:"env"`
	URL     string      `json:"url"`
	Headers []NameValue `json:"headers"`
}

func (a *Agente) canLoad() bool { return a.Carregar != nil || a.LoadSessionWith != nil }

type promptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Resource struct {
		URI  string `json:"uri"`
		Text string `json:"text"`
	} `json:"resource"`
}

// joinPrompt turns the content blocks into the prompt text: text blocks as
// they are, resource links (baseline in ACP) and text resources on lines of
// their own. Binary blocks are counted as ignored: their capabilities are not
// advertised.
func joinPrompt(blocks []promptBlock) (text string, ignored int) {
	var b strings.Builder
	ownLine := false
	add := func(s string, block bool) {
		if b.Len() > 0 && (block || ownLine) && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(s)
		ownLine = block
	}
	for _, p := range blocks {
		switch {
		case p.Type == "" || p.Type == "text":
			if p.Text != "" {
				add(p.Text, false)
			}
		case p.Type == "resource_link" && p.URI != "":
			name := p.Name
			if name == "" {
				name = p.URI
			}
			add("["+name+"]("+p.URI+")", true)
		case p.Type == "resource" && p.Resource.Text != "":
			add("Resource "+p.Resource.URI+":\n"+p.Resource.Text, true)
		default:
			ignored++
		}
	}
	return b.String(), ignored
}
