package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
)

// callerSessionContext captures ambient host hints from the MCP server's own process environment
// (since the MCP server is spawned directly by the external agent/IDE client).
type callerSessionContext struct {
	Cwd        string
	OrcaPane   string
	Engine     string
	SessionID  string
}

func detectCallerSessionContext() callerSessionContext {
	var out callerSessionContext
	if wd, err := os.Getwd(); err == nil && strings.TrimSpace(wd) != "" {
		out.Cwd = filepath.Clean(wd)
	}
	if pk := strings.TrimSpace(os.Getenv("ORCA_PANE_KEY")); pk != "" {
		out.OrcaPane = pk
	}

	// Best-effort engine & session ID detection from well-known CLI/IDE environment variables.
	envFirst := func(keys ...string) string {
		for _, k := range keys {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				return v
			}
		}
		return ""
	}
	if sid := envFirst("AGY_CONVERSATION_ID", "ANTIGRAVITY_CONVERSATION_ID", "ANTIGRAVITY_SESSION_ID"); sid != "" {
		out.SessionID = sid
		if out.Engine == "" {
			out.Engine = "agy"
		}
	} else if sid := envFirst("CLAUDE_SESSION_ID", "CLAUDE_CODE_SESSION_ID"); sid != "" {
		out.SessionID = sid
		if out.Engine == "" {
			out.Engine = "claude"
		}
	} else if sid := envFirst("CODEX_SESSION_ID", "CODEX_THREAD_ID"); sid != "" {
		out.SessionID = sid
		if out.Engine == "" {
			out.Engine = "codex"
		}
	}

	if out.Engine == "" {
		switch {
		case envFirst("ANTIGRAVITY_CLI", "AGY_CLI_VERSION", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_VERSION") != "":
			out.Engine = "agy"
		case envFirst("CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_VERSION") != "":
			out.Engine = "claude"
		case envFirst("CODEX_SANDBOX", "CODEX_CLI_VERSION", "CODEX_CI") != "":
			out.Engine = "codex"
		case envFirst("CURSOR_TRACE_ID", "CURSOR_AGENT", "CURSOR_CLI") != "":
			out.Engine = "cursor"
		}
	}
	if out.Engine == "" {
		tp := strings.ToLower(strings.TrimSpace(os.Getenv("TERM_PROGRAM")))
		switch {
		case strings.Contains(tp, "cursor"):
			out.Engine = "cursor"
		case strings.Contains(tp, "windsurf"):
			out.Engine = "windsurf"
		case strings.Contains(tp, "antigravity"):
			out.Engine = "agy"
		case strings.Contains(tp, "orca"):
			out.Engine = "orca"
		}
	}
	return out
}
