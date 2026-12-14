package core

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"
)

// MCPServerAnalysis describes one server in an MCP client config, for static
// checks in other tools (holden). No network calls are made.
type MCPServerAnalysis struct {
	// Name is the server's key in the config.
	Name string
	// Key is the object holding the server: "mcpServers" in most clients,
	// "servers" in VS Code.
	Key string
	// Type is the type field as written ("stdio", "http", "sse", ...), "" when
	// absent.
	Type string
	// Transport is "stdio" for a server started from a command, otherwise
	// "http" or "sse": from Type when set, else "http" for httpUrl (Gemini's
	// streamable HTTP) and url.
	Transport string
	// Command and Args are how a stdio server is started.
	Command string
	Args    []string
	// URL is the endpoint of an HTTP or SSE server (url, or Gemini's httpUrl).
	URL string
	// Env and Headers are the env and headers objects with their values as
	// written, so a caller can tell a literal from a ${VAR} or ${input:...}
	// reference.
	Env     map[string]string
	Headers map[string]string
	// Runner and MutableRef come from the same check ghat audit reports:
	// the package runner or container runtime ("npx", "uvx", "docker", ...)
	// and "<reference> (<why it floats>)". MutableRef is "" when the server is
	// pinned, local, or reached by URL.
	Runner     string
	MutableRef string
	// Line is the 1-indexed line of the server's key in the file, found by
	// text search; 0 when it can't be placed.
	Line int
}

// IsMCPConfig reports whether path is an MCP client config ghat reads:
// .mcp.json, .vscode/mcp.json, .cursor/mcp.json, claude_desktop_config.json or
// .gemini/settings.json, outside node_modules and vendor.
func IsMCPConfig(path string) bool { return isMCPConfig(path) }

type mcpServerFull struct {
	Type    string            `json:"type"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	URL     string            `json:"url"`
	HTTPURL string            `json:"httpUrl"`
	Env     map[string]string `json:"env"`
	Headers map[string]string `json:"headers"`
}

// AnalyzeMCPConfig returns the servers in an MCP client config, sorted by key
// then name. Comments and trailing commas are tolerated, as editors write
// them; content that still isn't JSON yields nothing.
func AnalyzeMCPConfig(content []byte) []MCPServerAnalysis {
	body := bytes.TrimPrefix(content, []byte("\xef\xbb\xbf"))
	var cfg map[string]json.RawMessage
	if err := json.Unmarshal(body, &cfg); err != nil {
		if err := json.Unmarshal(stripJSONC(body), &cfg); err != nil {
			return nil
		}
	}

	var out []MCPServerAnalysis
	for _, key := range mcpServerKeys {
		var servers map[string]json.RawMessage
		if raw, ok := cfg[key]; !ok || json.Unmarshal(raw, &servers) != nil {
			continue
		}
		names := make([]string, 0, len(servers))
		for name := range servers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			var s mcpServerFull
			if json.Unmarshal(servers[name], &s) != nil {
				continue
			}
			a := MCPServerAnalysis{
				Name: name, Key: key, Type: s.Type,
				Command: s.Command, Args: s.Args,
				Env: s.Env, Headers: s.Headers,
				Line: mcpServerLine(body, key, name),
			}
			switch {
			case s.HTTPURL != "":
				a.URL, a.Transport = s.HTTPURL, "http"
			case s.URL != "":
				a.URL, a.Transport = s.URL, "http"
			case s.Command != "":
				a.Transport = "stdio"
			}
			if t := strings.ToLower(s.Type); t == "sse" || t == "http" || t == "stdio" {
				a.Transport = t
			} else if t == "streamable-http" || t == "streamablehttp" {
				a.Transport = "http"
			}
			if s.Command != "" {
				a.Runner, a.MutableRef = mcpMutableRef(s.Command, s.Args)
				if a.MutableRef == "" {
					a.Runner = ""
				}
			}
			out = append(out, a)
		}
	}
	return out
}

// mcpServerLine finds the line of "name": after the "key": object in body.
func mcpServerLine(body []byte, key, name string) int {
	start := bytes.Index(body, []byte(`"`+key+`"`))
	if start < 0 {
		return 0
	}
	rel := bytes.Index(body[start:], []byte(`"`+name+`"`))
	if rel < 0 {
		return 0
	}
	return bytes.Count(body[:start+rel], []byte("\n")) + 1
}
