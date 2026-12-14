package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// MCP server configs checked into a repo launch tools through package
// runners and container runtimes. A server started as `npx -y some-server`
// or `uvx some-server` fetches whatever is newest on every launch, so the
// config pins nothing. This file finds those mutable references, the same
// class of float findRunInstalls reports in run: steps.

// isMCPConfig reports whether path is an MCP client config that ghat knows how
// to read: .mcp.json, .vscode/mcp.json, .cursor/mcp.json,
// claude_desktop_config.json and .gemini/settings.json. A copy that ships
// inside node_modules or vendor belongs to the dependency, not this repo.
func isMCPConfig(path string) bool {
	parts := strings.Split(strings.ReplaceAll(path, `\`, "/"), "/")
	dirs, base := parts[:len(parts)-1], parts[len(parts)-1]
	for _, d := range dirs {
		if d == "node_modules" || d == "vendor" {
			return false
		}
	}
	parent := ""
	if len(dirs) > 0 {
		parent = dirs[len(dirs)-1]
	}
	switch {
	case base == ".mcp.json", base == "claude_desktop_config.json":
		return true
	case base == "mcp.json" && (parent == ".vscode" || parent == ".cursor"):
		return true
	case base == "settings.json" && parent == ".gemini":
		return true
	}
	return false
}

// mcpServerKeys are the objects that hold the server definitions: mcpServers
// in most clients, servers in VS Code.
var mcpServerKeys = []string{"mcpServers", "servers"}

type mcpServer struct {
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// findMCPUnpinned returns one label per MCP server that starts from a mutable
// reference, e.g. "mcp-npx: fs: some-server (no version)". Servers are sorted
// by name. Servers reached by url and locally installed commands have nothing
// to pin and are not reported. Content that is not valid JSON (comments and
// trailing commas are tolerated, as editors write them) yields nothing.
func findMCPUnpinned(body []byte) []string {
	var cfg map[string]json.RawMessage
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	if err := json.Unmarshal(body, &cfg); err != nil {
		if err := json.Unmarshal(stripJSONC(body), &cfg); err != nil {
			return nil
		}
	}

	var out []string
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
			var s mcpServer
			if json.Unmarshal(servers[name], &s) != nil || s.Command == "" {
				continue
			}
			if tool, detail := mcpMutableRef(s.Command, s.Args); detail != "" {
				out = append(out, fmt.Sprintf("mcp-%s: %s: %s", tool, name, detail))
			}
		}
	}
	return out
}

// mcpMutableRef inspects the command a server runs. It returns the runner
// ("npx", "uvx", "docker", ...) and "<reference> (<why it floats>)", or an empty
// detail when the command is pinned, is not a package or image runner, or runs
// something local.
func mcpMutableRef(command string, args []string) (tool, detail string) {
	base := mcpCommandName(command)
	// cmd /c npx ... is how Windows clients launch npx.
	if base == "cmd" && len(args) >= 2 && (strings.EqualFold(args[0], "/c") || strings.EqualFold(args[0], "/k")) {
		base, args = mcpCommandName(args[1]), args[2:]
	}

	var spec string
	var ok bool
	switch {
	case base == "npx":
		tool, spec, ok = "npx", npmSpec(args), true
	case base == "bunx":
		tool, spec, ok = "bunx", npmSpec(args), true
	case base == "pnpm" && len(args) > 0 && args[0] == "dlx":
		tool, spec, ok = "pnpm-dlx", npmSpec(args[1:]), true
	case base == "yarn" && len(args) > 0 && args[0] == "dlx":
		tool, spec, ok = "yarn-dlx", npmSpec(args[1:]), true
	case base == "uvx":
		tool, spec, ok = "uvx", pythonSpec(args, uvxValueFlags, "--from"), true
	case base == "uv" && len(args) > 1 && args[0] == "tool" && args[1] == "run":
		tool, spec, ok = "uvx", pythonSpec(args[2:], uvxValueFlags, "--from"), true
	case base == "pipx" && len(args) > 0 && args[0] == "run":
		tool, spec, ok = "pipx", pythonSpec(args[1:], pipxValueFlags, "--spec"), true
	case (base == "docker" || base == "podman") && len(args) > 0 && args[0] == "run":
		tool, spec, ok = "docker", dockerImage(args[1:]), true
	}
	if !ok || spec == "" {
		return "", ""
	}

	var why string
	switch tool {
	case "npx", "bunx", "pnpm-dlx", "yarn-dlx":
		why = npmFloat(spec)
	case "uvx", "pipx":
		why = pythonFloat(spec)
	case "docker":
		if !strings.Contains(spec, "@sha256:") {
			why = "no digest"
		}
	}
	if why == "" {
		return "", ""
	}
	return tool, spec + " (" + why + ")"
}

// mcpCommandName reduces a command to its lower-case program name: no
// directory, no .cmd/.exe/.bat extension.
func mcpCommandName(command string) string {
	c := strings.ReplaceAll(command, `\`, "/")
	c = strings.ToLower(c[strings.LastIndex(c, "/")+1:])
	for _, ext := range []string{".cmd", ".exe", ".bat"} {
		c = strings.TrimSuffix(c, ext)
	}
	return c
}

var (
	exactNpmVersionRe = regexp.MustCompile(`^v?\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)
	gitCommitRe       = regexp.MustCompile(`#[0-9a-f]{40}$`)
	exactPythonRe     = regexp.MustCompile(`===?\s*\d`)
	numericVersionRe  = regexp.MustCompile(`^v?\d`)
)

// npmValueFlags take the next argument as their value.
var npmValueFlags = map[string]bool{
	"-c": true, "--call": true, "--registry": true, "--cache": true,
	"--prefix": true, "-w": true, "--workspace": true, "--userconfig": true,
}

// npmSpec returns the package an npx-style runner starts: the value of
// -p/--package when given, else the first positional argument.
func npmSpec(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			return a
		}
		if k, v, ok := strings.Cut(a, "="); ok {
			if k == "--package" || k == "-p" {
				return v
			}
			continue
		}
		switch {
		case a == "-p" || a == "--package":
			if i+1 < len(args) {
				return args[i+1]
			}
			return ""
		case npmValueFlags[a]:
			i++
		}
	}
	return ""
}

// npmFloat explains why an npm package spec is not pinned, "" when it is.
func npmFloat(spec string) string {
	switch {
	case strings.HasPrefix(spec, ".") || strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "file:"):
		return "" // a local path
	case isGitSpec(spec):
		if gitCommitRe.MatchString(spec) {
			return ""
		}
		return "no commit pin"
	}
	at := strings.LastIndex(spec, "@")
	if at <= 0 { // no @, or only the @ of a scope
		return "no version"
	}
	if v := spec[at+1:]; !exactNpmVersionRe.MatchString(v) {
		return fmt.Sprintf("floating version %q", v)
	}
	return ""
}

// isGitSpec reports whether an npm spec names a git repo or URL rather than a
// registry package: github:org/repo, git+https://..., org/repo shorthand.
func isGitSpec(spec string) bool {
	if strings.Contains(spec, "://") {
		return true
	}
	for _, p := range []string{"github:", "gitlab:", "bitbucket:", "gist:", "git+", "git@"} {
		if strings.HasPrefix(spec, p) {
			return true
		}
	}
	return !strings.HasPrefix(spec, "@") && strings.Contains(spec, "/")
}

// uvxValueFlags and pipxValueFlags take the next argument as their value.
var (
	uvxValueFlags = map[string]bool{
		"--from": true, "--with": true, "-p": true, "--python": true,
		"--with-requirements": true, "--with-editable": true,
		"-i": true, "--index": true, "--index-url": true, "--extra-index-url": true,
		"-f": true, "--find-links": true, "-c": true, "--constraints": true,
		"--env-file": true, "--directory": true, "--project": true,
		"--config-file": true, "--cache-dir": true, "--default-index": true,
	}
	pipxValueFlags = map[string]bool{
		"--spec": true, "--python": true, "--pip-args": true, "--index-url": true,
		"--path": true, "--suffix": true,
	}
)

// pythonSpec returns the package a uvx- or pipx-style runner starts: the value
// of specFlag (--from, --spec) when given, else the first positional argument.
// A script path or URL is not a package and yields "".
func pythonSpec(args []string, valueFlags map[string]bool, specFlag string) string {
	spec, positional := "", ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if positional == "" {
				positional = a
			}
			continue
		}
		if k, v, ok := strings.Cut(a, "="); ok {
			if k == specFlag {
				spec = v
			}
			continue
		}
		if valueFlags[a] && i+1 < len(args) {
			if a == specFlag {
				spec = args[i+1]
			}
			i++
		}
	}
	if spec == "" {
		spec = positional
	}
	if strings.Contains(spec, "://") || strings.HasSuffix(spec, ".py") {
		return ""
	}
	return spec
}

// pythonFloat explains why a PyPI spec is not pinned, "" when it is: pinned
// with == / ===, or with @<version>.
func pythonFloat(spec string) string {
	if exactPythonRe.MatchString(spec) {
		return ""
	}
	if at := strings.LastIndex(spec, "@"); at > 0 {
		if v := spec[at+1:]; numericVersionRe.MatchString(v) {
			return ""
		} else {
			return fmt.Sprintf("floating version %q", v)
		}
	}
	return "no == version"
}

// dockerValueFlags take the next argument as their value.
var dockerValueFlags = map[string]bool{
	"-e": true, "--env": true, "--env-file": true, "-v": true, "--volume": true,
	"--mount": true, "-p": true, "--publish": true, "--name": true,
	"--network": true, "--net": true, "-w": true, "--workdir": true,
	"-u": true, "--user": true, "--entrypoint": true, "-l": true, "--label": true,
	"--add-host": true, "--platform": true, "--pull": true, "--cap-add": true,
	"--cap-drop": true, "--device": true, "-m": true, "--memory": true,
	"--cpus": true, "--restart": true, "-h": true, "--hostname": true,
	"--ulimit": true, "--security-opt": true, "--tmpfs": true,
	"--log-driver": true, "--group-add": true,
}

// dockerImage returns the image of a `docker run` argument list: the first
// argument that is neither a flag nor a flag's value.
func dockerImage(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			return a
		}
		if !strings.Contains(a, "=") && dockerValueFlags[a] {
			i++
		}
	}
	return ""
}

// stripJSONC turns the JSON-with-comments editors write into plain JSON: it
// drops // and /* */ comments and trailing commas, leaving strings untouched.
func stripJSONC(in []byte) []byte {
	var noComments []byte
	inStr := false
	for i := 0; i < len(in); i++ {
		c := in[i]
		switch {
		case inStr:
			noComments = append(noComments, c)
			if c == '\\' && i+1 < len(in) {
				i++
				noComments = append(noComments, in[i])
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
			noComments = append(noComments, c)
		case c == '/' && i+1 < len(in) && in[i+1] == '/':
			for i < len(in) && in[i] != '\n' {
				i++
			}
			noComments = append(noComments, '\n')
		case c == '/' && i+1 < len(in) && in[i+1] == '*':
			i += 2
			for i+1 < len(in) && (in[i] != '*' || in[i+1] != '/') {
				i++
			}
			i++
		default:
			noComments = append(noComments, c)
		}
	}

	var out []byte
	inStr = false
	for i := 0; i < len(noComments); i++ {
		c := noComments[i]
		switch {
		case inStr:
			out = append(out, c)
			if c == '\\' && i+1 < len(noComments) {
				i++
				out = append(out, noComments[i])
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
			out = append(out, c)
		case c == ',':
			j := i + 1
			for j < len(noComments) && (noComments[j] == ' ' || noComments[j] == '\t' || noComments[j] == '\r' || noComments[j] == '\n') {
				j++
			}
			if j < len(noComments) && (noComments[j] == '}' || noComments[j] == ']') {
				continue // trailing comma
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}

// scanLocalMCP walks the local file set for MCP client configs that start
// servers from a mutable reference.
func (f *Flags) scanLocalMCP() []string {
	var out []string
	for _, file := range f.Entries {
		if !isMCPConfig(file) {
			continue
		}
		body, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(f.Directory, file)
		if err != nil {
			rel = file
		}
		for _, hit := range findMCPUnpinned(body) {
			out = append(out, rel+": "+hit)
		}
	}
	return out
}
