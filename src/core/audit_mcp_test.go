package core

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestIsMCPConfig(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{".mcp.json", true},
		{"a/b/.mcp.json", true},
		{".vscode/mcp.json", true},
		{"proj/.vscode/mcp.json", true},
		{`proj\.vscode\mcp.json`, true},
		{".cursor/mcp.json", true},
		{"claude_desktop_config.json", true},
		{".gemini/settings.json", true},
		// Not MCP configs.
		{"settings.json", false},
		{"mcp.json", false},
		{".vscode/settings.json", false},
		{"package.json", false},
		// A dependency's own config is not checked into this repo.
		{"node_modules/pkg/.mcp.json", false},
		{"vendor/x/.mcp.json", false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if got := isMCPConfig(tt.path); got != tt.want {
				t.Errorf("isMCPConfig(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func mcp(servers string) string { return `{"mcpServers":{` + servers + `}}` }

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestFindMCPUnpinned(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "npx with no version",
			body: mcp(`"fs":{"command":"npx","args":["-y","@modelcontextprotocol/server-filesystem","/tmp"]}`),
			want: []string{`mcp-npx: fs: @modelcontextprotocol/server-filesystem (no version)`},
		},
		{
			name: "npx scoped package pinned",
			body: mcp(`"fs":{"command":"npx","args":["-y","@modelcontextprotocol/server-filesystem@2025.1.14"]}`),
		},
		{
			name: "npx unscoped pinned",
			body: mcp(`"s":{"command":"npx","args":["--yes","some-server@1.4.0"]}`),
		},
		{
			name: "npx latest",
			body: mcp(`"s":{"command":"npx","args":["-y","some-server@latest"]}`),
			want: []string{`mcp-npx: s: some-server@latest (floating version "latest")`},
		},
		{
			name: "npx next",
			body: mcp(`"s":{"command":"npx","args":["-y","@scope/some-server@next"]}`),
			want: []string{`mcp-npx: s: @scope/some-server@next (floating version "next")`},
		},
		{
			name: "npx range",
			body: mcp(`"s":{"command":"npx","args":["-y","some-server@^1.2.0"]}`),
			want: []string{`mcp-npx: s: some-server@^1.2.0 (floating version "^1.2.0")`},
		},
		{
			name: "npx major only is a range",
			body: mcp(`"s":{"command":"npx","args":["-y","some-server@1"]}`),
			want: []string{`mcp-npx: s: some-server@1 (floating version "1")`},
		},
		{
			name: "npx major.minor is a range",
			body: mcp(`"s":{"command":"npx","args":["-y","some-server@1.2"]}`),
			want: []string{`mcp-npx: s: some-server@1.2 (floating version "1.2")`},
		},
		{
			name: "npx wildcard is a range",
			body: mcp(`"s":{"command":"npx","args":["-y","some-server@1.x"]}`),
			want: []string{`mcp-npx: s: some-server@1.x (floating version "1.x")`},
		},
		{
			name: "npx exact prerelease is pinned",
			body: mcp(`"s":{"command":"npx","args":["-y","some-server@1.2.3-beta.1"]}`),
		},
		{
			name: "npx git spec without a commit",
			body: mcp(`"s":{"command":"npx","args":["-y","github:org/some-server"]}`),
			want: []string{`mcp-npx: s: github:org/some-server (no commit pin)`},
		},
		{
			name: "npx git spec at a commit",
			body: mcp(`"s":{"command":"npx","args":["-y","github:org/some-server#0123456789abcdef0123456789abcdef01234567"]}`),
		},
		{
			name: "npx.cmd on windows",
			body: mcp(`"s":{"command":"npx.cmd","args":["-y","some-server"]}`),
			want: []string{`mcp-npx: s: some-server (no version)`},
		},
		{
			name: "cmd /c wrapper around npx",
			body: mcp(`"s":{"command":"cmd","args":["/c","npx","-y","some-server"]}`),
			want: []string{`mcp-npx: s: some-server (no version)`},
		},
		{
			name: "bunx",
			body: mcp(`"s":{"command":"bunx","args":["some-server"]}`),
			want: []string{`mcp-bunx: s: some-server (no version)`},
		},
		{
			name: "pnpm dlx next",
			body: mcp(`"s":{"command":"pnpm","args":["dlx","some-server@next"]}`),
			want: []string{`mcp-pnpm-dlx: s: some-server@next (floating version "next")`},
		},
		{
			name: "pnpm other subcommand is not a runner",
			body: mcp(`"s":{"command":"pnpm","args":["start"]}`),
		},
		{
			name: "yarn dlx",
			body: mcp(`"s":{"command":"yarn","args":["dlx","some-server"]}`),
			want: []string{`mcp-yarn-dlx: s: some-server (no version)`},
		},
		{
			name: "uvx with no version",
			body: mcp(`"git":{"command":"uvx","args":["mcp-server-git"]}`),
			want: []string{`mcp-uvx: git: mcp-server-git (no == version)`},
		},
		{
			name: "uvx pinned with ==",
			body: mcp(`"git":{"command":"uvx","args":["mcp-server-git==0.6.2"]}`),
		},
		{
			name: "uvx pinned with @",
			body: mcp(`"git":{"command":"uvx","args":["mcp-server-git@0.6.2"]}`),
		},
		{
			name: "uvx pinned with extras",
			body: mcp(`"git":{"command":"uvx","args":["mcp-server[cli]==1.0.0"]}`),
		},
		{
			name: "uvx latest",
			body: mcp(`"git":{"command":"uvx","args":["mcp-server-git@latest"]}`),
			want: []string{`mcp-uvx: git: mcp-server-git@latest (floating version "latest")`},
		},
		{
			name: "uvx --from unpinned",
			body: mcp(`"git":{"command":"uvx","args":["--from","mcp-server-git","mcp-server-git"]}`),
			want: []string{`mcp-uvx: git: mcp-server-git (no == version)`},
		},
		{
			name: "uvx --from pinned",
			body: mcp(`"git":{"command":"uvx","args":["--from","mcp-server-git==0.6.2","mcp-server-git"]}`),
		},
		{
			name: "uvx flag with a value before the package",
			body: mcp(`"git":{"command":"uvx","args":["--python","3.12","mcp-server-git"]}`),
			want: []string{`mcp-uvx: git: mcp-server-git (no == version)`},
		},
		{
			name: "uv tool run",
			body: mcp(`"git":{"command":"uv","args":["tool","run","mcp-server-git"]}`),
			want: []string{`mcp-uvx: git: mcp-server-git (no == version)`},
		},
		{
			name: "uv run is not a tool runner",
			body: mcp(`"git":{"command":"uv","args":["run","server.py"]}`),
		},
		{
			name: "pipx run unpinned",
			body: mcp(`"s":{"command":"pipx","args":["run","mcp-server-git"]}`),
			want: []string{`mcp-pipx: s: mcp-server-git (no == version)`},
		},
		{
			name: "pipx run --spec pinned",
			body: mcp(`"s":{"command":"pipx","args":["run","--spec","mcp-server-git==0.6.2","mcp-server-git"]}`),
		},
		{
			name: "docker image with a tag only",
			body: mcp(`"s":{"command":"docker","args":["run","-i","--rm","-e","TOKEN","ghcr.io/org/server:1.2"]}`),
			want: []string{`mcp-docker: s: ghcr.io/org/server:1.2 (no digest)`},
		},
		{
			name: "docker image with no tag",
			body: mcp(`"s":{"command":"docker","args":["run","-i","--rm","org/server"]}`),
			want: []string{`mcp-docker: s: org/server (no digest)`},
		},
		{
			name: "docker image pinned by digest",
			body: mcp(`"s":{"command":"docker","args":["run","-i","--rm","ghcr.io/org/server@` + digest + `"]}`),
		},
		{
			name: "docker tag plus digest",
			body: mcp(`"s":{"command":"docker","args":["run","-i","ghcr.io/org/server:1.2@` + digest + `"]}`),
		},
		{
			name: "docker flags with values before the image",
			body: mcp(`"s":{"command":"docker","args":["run","-i","--rm","--name","mcp","-v","/a:/b","--mount","type=bind,src=/a,dst=/b","-e","K=V","--network=host","org/server:2","--flag"]}`),
			want: []string{`mcp-docker: s: org/server:2 (no digest)`},
		},
		{
			name: "docker without run",
			body: mcp(`"s":{"command":"docker","args":["exec","-i","c","sh"]}`),
		},
		{
			name: "podman",
			body: mcp(`"s":{"command":"podman","args":["run","--rm","org/server:1"]}`),
			want: []string{`mcp-docker: s: org/server:1 (no digest)`},
		},
		{
			name: "remote url server",
			body: mcp(`"r":{"url":"https://example.com/mcp"}`),
		},
		{
			name: "local command",
			body: mcp(`"l":{"command":"node","args":["server.js"]}`),
		},
		{
			name: "no command",
			body: mcp(`"x":{}`),
		},
		{
			name: "servers sorted by name, only the floating ones reported",
			body: mcp(`"zed":{"command":"npx","args":["z-server"]},"alpha":{"command":"npx","args":["a-server"]},"ok":{"command":"npx","args":["o-server@1.0.0"]}`),
			want: []string{
				`mcp-npx: alpha: a-server (no version)`,
				`mcp-npx: zed: z-server (no version)`,
			},
		},
		{
			name: "vs code servers key",
			body: `{"servers":{"s":{"command":"npx","args":["-y","some-server"]}}}`,
			want: []string{`mcp-npx: s: some-server (no version)`},
		},
		{
			name: "gemini settings with other keys",
			body: `{"theme":"dark","mcpServers":{"s":{"command":"uvx","args":["some-server"]}},"x":[1,2]}`,
			want: []string{`mcp-uvx: s: some-server (no == version)`},
		},
		{
			name: "jsonc comments and trailing commas",
			body: "{\n  // the filesystem server\n  \"mcpServers\": {\n    /* block */\n    \"fs\": {\"command\": \"npx\", \"args\": [\"-y\", \"some-server\",],}, // trailing\n  },\n}\n",
			want: []string{`mcp-npx: fs: some-server (no version)`},
		},
		{
			name: "comment markers inside strings are not comments",
			body: `{"mcpServers":{"s":{"command":"npx","args":["-y","some-server"],"env":{"URL":"https://x.example//y","K":"/* not a comment */"}}}}`,
			want: []string{`mcp-npx: s: some-server (no version)`},
		},
		{
			name: "invalid json",
			body: `{"mcpServers": {`,
		},
		{
			name: "empty file",
			body: ``,
		},
		{
			name: "mcpServers is not an object",
			body: `{"mcpServers": 3}`,
		},
		{
			name: "args are not strings",
			body: mcp(`"s":{"command":"npx","args":[1,2]}`),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findMCPUnpinned([]byte(tt.body))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("findMCPUnpinned() = %#v\n                   want %#v", got, tt.want)
			}
		})
	}
}

func TestScanLocalMCP(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) string {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	entries := []string{
		write(".mcp.json", mcp(`"fs":{"command":"npx","args":["-y","some-server"]}`)),
		write(filepath.Join(".vscode", "mcp.json"), `{"servers":{"g":{"command":"uvx","args":["mcp-server-git"]}}}`),
		write(filepath.Join(".cursor", "mcp.json"), mcp(`"p":{"command":"npx","args":["pinned@1.0.0"]}`)),
		// A dependency's config must not be reported.
		write(filepath.Join("node_modules", "dep", ".mcp.json"), mcp(`"d":{"command":"npx","args":["dep-server"]}`)),
		write("package.json", `{"mcpServers":{"nope":{"command":"npx","args":["x"]}}}`),
	}

	f := &Flags{Directory: dir, Entries: entries}
	got := f.scanLocalMCP()
	want := []string{
		".mcp.json: mcp-npx: fs: some-server (no version)",
		filepath.Join(".vscode", "mcp.json") + ": mcp-uvx: g: mcp-server-git (no == version)",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("scanLocalMCP() = %#v\n              want %#v", got, want)
	}
}

func TestAuditReportsUnpinnedMCPServers(t *testing.T) {
	audit := func(t *testing.T, config string) error {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ".mcp.json"), []byte(config), 0o644); err != nil {
			t.Fatal(err)
		}
		entries, err := GetFiles(dir)
		if err != nil {
			t.Fatal(err)
		}
		f := &Flags{Directory: dir, Entries: entries, Sources: []string{SourceGHA}}
		return f.Audit()
	}

	err := audit(t, mcp(`"fs":{"command":"npx","args":["-y","some-server"]}`))
	if err == nil || !strings.Contains(err.Error(), "1 local unpinned installs") {
		t.Errorf("unpinned MCP server: err = %v, want it to report 1 local unpinned installs", err)
	}

	if err := audit(t, mcp(`"fs":{"command":"npx","args":["-y","some-server@1.0.0"]}`)); err != nil {
		t.Errorf("pinned MCP server: err = %v, want nil", err)
	}
}
