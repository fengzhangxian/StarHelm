package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

// HeadlessMode selects how a single-turn headless invocation isolates state from the user's interactive workspace.
type HeadlessMode string

const (
	// HeadlessModeEphemeral runs isolated & session-free (AI split, DingTalk triage/polish, release extract):
	// never pollutes desktop tabs/sessions, disables desktop hooks, and isolates slow/hanging user MCP servers.
	HeadlessModeEphemeral HeadlessMode = "ephemeral"
	// HeadlessModePersistent reuses the user's normal station config/MCP environment while still honoring
	// PermissionMode (e.g. PermReadOnly) for scenarios that intentionally share interactive station behavior.
	HeadlessModePersistent HeadlessMode = "persistent"
)

// HeadlessTurnSpec unifies single-turn agent execution across all StarHelm stations on top of internal/agents,
// sharing CLI flags, sandbox safety, model/effort conflict guards, and error diagnostics with Todo runners.
type HeadlessTurnSpec struct {
	StationID          domain.StationID
	ExecutablePath     string
	WorkDir            string
	ExtraDirs          []string
	ImagePaths         []string
	Model              string
	Effort             string
	PermissionMode        domain.PermissionMode
	Mode                  HeadlessMode
	AllowReadOnlyTools    bool
	AllowFullCapabilities bool
	EnableSlashCommands   bool
	ResumeSessionID       string
	StationOverride       domain.StationOverride
	CustomAgent        *domain.CustomAgentConfig
	SystemPrompt       string
	UserPrompt         string
	Temperature        float64
}

// AgyModelHasExplicitEffort reports whether an Antigravity model ID already encodes an effort tier
// (e.g. "gemini-4-neon-high", "claude-opus-5-5-xhigh"); passing --effort alongside such models causes agy to exit 1.
func AgyModelHasExplicitEffort(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, suf := range []string{"-none", "-minimal", "-low", "-medium", "-high", "-xhigh", "-max"} {
		if strings.HasSuffix(m, suf) {
			return true
		}
	}
	return false
}

// CodexSandboxSafeEnv strips Microsoft\WindowsApps from PATH on Windows so Codex's restricted-token
// read-only sandbox (CreateProcessAsUserW) uses System32 powershell.exe/cmd.exe instead of failing with
// Error 5 (Access Denied) on Microsoft Store AppExecutionAlias pwsh.exe.
func CodexSandboxSafeEnv() []string {
	env := os.Environ()
	if runtime.GOOS != "windows" {
		return env
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 || !strings.EqualFold(kv[:eq], "PATH") {
			out = append(out, kv)
			continue
		}
		parts := strings.Split(kv[eq+1:], ";")
		kept := make([]string, 0, len(parts))
		for _, p := range parts {
			low := strings.ToLower(strings.TrimSpace(p))
			if low == "" || strings.Contains(low, `microsoft\windowsapps`) {
				continue
			}
			kept = append(kept, p)
		}
		out = append(out, kv[:eq+1]+strings.Join(kept, ";"))
	}
	return out
}

// AgyIsolatedMCPEnv returns a child environment with USERPROFILE/HOME pointed to a clean temp directory
// so ephemeral `agy` helper turns authenticate via the OS keyring without blocking on slow/hanging user MCP
// servers (e.g. dbx/obsidian taking 60s+) or polluting the user's Antigravity conversation history.
func AgyIsolatedMCPEnv() ([]string, func()) {
	env, _, cleanup := agyIsolatedMCPEnvWithDir()
	return env, cleanup
}

func agyIsolatedMCPEnvWithDir() ([]string, string, func()) {
	tmpHome, err := os.MkdirTemp("", "starhelm-agy-iso-*")
	if err != nil {
		return nil, "", func() {}
	}
	env := os.Environ()
	out := make([]string, 0, len(env)+5)
	hasUserProfile := false
	hasHome := false
	hasAgyNoAutoUpdate := false
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			out = append(out, kv)
			continue
		}
		k := kv[:eq]
		ku := strings.ToUpper(k)
		if ku == "ORCA_AGENT_HOOK_PORT" || ku == "ORCA_AGENT_HOOK_TOKEN" || ku == "ORCA_PANE_KEY" || ku == "ORCA_AGENT_HOOK_ENDPOINT" {
			continue
		}
		if strings.EqualFold(k, "USERPROFILE") {
			out = append(out, k+"="+tmpHome)
			hasUserProfile = true
		} else if strings.EqualFold(k, "HOME") {
			out = append(out, k+"="+tmpHome)
			hasHome = true
		} else if strings.EqualFold(k, "AGY_CLI_DISABLE_AUTO_UPDATE") {
			out = append(out, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
			hasAgyNoAutoUpdate = true
		} else {
			out = append(out, kv)
		}
	}
	if !hasUserProfile {
		out = append(out, "USERPROFILE="+tmpHome)
	}
	if !hasHome {
		out = append(out, "HOME="+tmpHome)
	}
	if !hasAgyNoAutoUpdate {
		// Prevent ephemeral agy turns (whose fresh tmpHome lacks last_check.timestamp) from
		// spawning detached `agy.exe --bg-updater` processes that flash Windows Terminal.
		out = append(out, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	}
	out = append(out, "DISABLE_AUTOUPDATER=1", "DISABLE_AUTO_UPDATE=true")
	return out, tmpHome, func() { _ = os.RemoveAll(tmpHome) }
}

// CollapseExtraDirs deduplicates directory paths, removes entries already contained inside an ancestor directory
// (e.g. when both D:\repo-root and D:\repo-root\sub are present), and caps the list to maxDirs.
func CollapseExtraDirs(workDir string, dirs []string, maxDirs int) []string {
	normPath := func(p string) string {
		c := filepath.Clean(strings.TrimSpace(p))
		if runtime.GOOS == "windows" {
			return strings.ToLower(c)
		}
		return c
	}
	isSubPath := func(child, parent string) bool {
		if child == parent {
			return true
		}
		sep := string(filepath.Separator)
		if !strings.HasSuffix(parent, sep) {
			parent += sep
		}
		return strings.HasPrefix(child, parent)
	}

	valid := make([]string, 0, len(dirs))
	seen := map[string]bool{}
	wdNorm := ""
	if strings.TrimSpace(workDir) != "" {
		wdNorm = normPath(workDir)
		seen[wdNorm] = true
	}
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() {
			continue
		}
		n := normPath(d)
		if seen[n] {
			continue
		}
		seen[n] = true
		valid = append(valid, filepath.Clean(d))
	}
	// Collapse subdirectories covered by an ancestor in valid (or workDir) while preserving
	// caller priority order (e.g. relevance-ranked repos for AI Split) before capping at maxDirs.
	norms := make([]string, len(valid))
	for i, d := range valid {
		norms[i] = normPath(d)
	}
	var kept []string
	for i, d := range valid {
		n := norms[i]
		if wdNorm != "" && isSubPath(n, wdNorm) {
			continue
		}
		coveredByAncestor := false
		for j, otherNorm := range norms {
			if j == i {
				continue
			}
			if len(otherNorm) < len(n) && isSubPath(n, otherNorm) {
				coveredByAncestor = true
				break
			}
		}
		if coveredByAncestor {
			continue
		}
		kept = append(kept, d)
		if maxDirs > 0 && len(kept) >= maxDirs {
			break
		}
	}
	return kept
}

// ExtractConciseCLIError picks the most actionable error line from CLI stderr output,
// skipping benign runtime warning lines (such as Claude SDK routing-group model notices or hook-disabled info).
func ExtractConciseCLIError(stderr string) string {
	lines := strings.Split(strings.ReplaceAll(stderr, "\r\n", "\n"), "\n")
	isBenignWarn := func(low string) bool {
		return strings.Contains(low, "[claude-code:unrecognized_model]") ||
			strings.Contains(low, "hooks module not loaded") ||
			strings.Contains(low, "experimentalwarning")
	}
	for i := len(lines) - 1; i >= 0; i-- {
		ln := strings.TrimSpace(lines[i])
		if ln == "" {
			continue
		}
		low := strings.ToLower(ln)
		if isBenignWarn(low) {
			continue
		}
		if strings.Contains(low, "error") || strings.Contains(low, "failed") || strings.Contains(low, "denied") || strings.Contains(low, "auth") || strings.Contains(low, "invalid") || strings.Contains(low, "rejected") || strings.Contains(low, "not supported") {
			return ln
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		ln := strings.TrimSpace(lines[i])
		if ln != "" && !isBenignWarn(strings.ToLower(ln)) {
			return ln
		}
	}
	return ""
}

// NormalizeHostSubAgentKind normalizes a sub-agent id or driver string to a canonical CLI station kind.
func NormalizeHostSubAgentKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "claudeagent", "claude-code", "claude_code":
		return "claude"
	case "codex":
		return "codex"
	case "antigravity", "agy":
		return "agy"
	case "cursor":
		return "cursor"
	default:
		return ""
	}
}

func headlessFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// ResolveHostSubAgentKind resolves the underlying station kind for host stations (Orca / T3 Code),
// honoring explicit caller selection (including custom aliases like T3 Code's "magpie" via SubAgent.Driver),
// station override defaults, and probed host defaults.
func ResolveHostSubAgentKind(requestedSubAgent string, ov domain.StationOverride, st domain.StationProbe) string {
	resolveSubID := func(raw string) string {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			return ""
		}
		for _, sa := range st.SubAgents {
			if strings.EqualFold(strings.TrimSpace(sa.ID), clean) || strings.EqualFold(strings.TrimSpace(sa.Name), clean) {
				if k := NormalizeHostSubAgentKind(headlessFirstNonEmpty(sa.Driver, sa.ID)); k != "" {
					return k
				}
			}
		}
		return NormalizeHostSubAgentKind(clean)
	}
	if k := resolveSubID(requestedSubAgent); k != "" {
		return k
	}
	if k := resolveSubID(ov.DefaultSubAgent); k != "" {
		return k
	}
	for _, sa := range st.SubAgents {
		if sa.Default {
			if k := NormalizeHostSubAgentKind(headlessFirstNonEmpty(sa.Driver, sa.ID)); k != "" {
				return k
			}
		}
	}
	return ""
}

func resolveHeadlessWorkDir(spec HeadlessTurnSpec) string {
	wd := strings.TrimSpace(spec.WorkDir)
	if wd == "" && (spec.AllowReadOnlyTools || spec.AllowFullCapabilities) && len(spec.ExtraDirs) > 0 {
		wd = strings.TrimSpace(spec.ExtraDirs[0])
	}
	if wd != "" {
		if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
			return wd
		}
	}
	return ""
}

func combineHeadlessPrompts(systemPrompt, userPrompt string) string {
	if sp := strings.TrimSpace(systemPrompt); sp != "" && !strings.Contains(userPrompt, sp) {
		return sp + "\n\n" + userPrompt
	}
	return userPrompt
}

// BuildClaudeHeadlessArgs constructs official Claude Code single-turn print args for ephemeral, persistent, or full-capability modes.
func BuildClaudeHeadlessArgs(spec HeadlessTurnSpec, legacy bool) ([]string, string) {
	validWorkDir := resolveHeadlessWorkDir(spec)
	if legacy {
		args := []string{"-p", "--output-format", "text", "--dangerously-skip-permissions"}
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "--model", m)
		}
		if spec.AllowFullCapabilities {
			return args, validWorkDir
		}
		if spec.AllowReadOnlyTools {
			args = append(args, "--tools", "Read,Grep,Glob")
		} else {
			args = append(args, "--tools", "")
		}
		return args, validWorkDir
	}

	effort := strings.ToLower(strings.TrimSpace(spec.Effort))
	if effort != "low" && effort != "medium" && effort != "high" {
		if spec.AllowFullCapabilities || spec.AllowReadOnlyTools {
			effort = "medium"
		} else {
			effort = "low"
		}
	}
	args := []string{
		"-p",
		"--output-format", "text",
		"--dangerously-skip-permissions",
		"--effort", effort,
	}
	if !spec.AllowFullCapabilities && spec.Mode != HeadlessModePersistent {
		args = append(args,
			"--strict-mcp-config",
			"--mcp-config", `{"mcpServers":{}}`,
			"--settings", `{"disableAllHooks":true}`,
			"--no-session-persistence",
		)
		if !spec.EnableSlashCommands {
			args = append(args, "--disable-slash-commands")
		}
	}
	if m := strings.TrimSpace(spec.Model); m != "" {
		args = append(args, "--model", m)
	}
	if spec.AllowFullCapabilities {
		if rid := strings.TrimSpace(spec.ResumeSessionID); rid != "" {
			args = append(args, "--resume", rid)
		}
		for _, d := range CollapseExtraDirs(validWorkDir, spec.ExtraDirs, 12) {
			args = append(args, "--add-dir", d)
		}
		return args, validWorkDir
	}
	if spec.AllowReadOnlyTools {
		args = append(args,
			"--permission-mode", "plan",
			"--tools", "Read,Grep,Glob",
			"--allowedTools", "Read,Grep,Glob",
		)
		if spec.Mode != HeadlessModePersistent {
			args = append(args, "--max-turns", "12")
		}
		for _, d := range CollapseExtraDirs(validWorkDir, spec.ExtraDirs, 12) {
			args = append(args, "--add-dir", d)
		}
	} else {
		args = append(args, "--tools", "")
	}
	return args, validWorkDir
}

// BuildCodexHeadlessArgs constructs official `codex exec` single-turn args (read-only by default, or full-access when AllowFullCapabilities=true).
func BuildCodexHeadlessArgs(spec HeadlessTurnSpec, legacy bool) ([]string, string) {
	args := []string{"exec", "--skip-git-repo-check"}
	if !legacy && !spec.AllowFullCapabilities && spec.Mode != HeadlessModePersistent {
		args = append(args, "--ephemeral")
	}
	sandboxMode := "read-only"
	if spec.AllowFullCapabilities {
		sandboxMode = "danger-full-access"
	}
	args = append(args, "-s", sandboxMode, "-c", `approval_policy="never"`)
	if !legacy && !spec.AllowFullCapabilities && spec.Mode != HeadlessModePersistent {
		args = append(args, "-c", "features.hooks=false")
	}
	if m := strings.TrimSpace(spec.Model); m != "" {
		args = append(args, "-m", m)
	}
	if ef := strings.ToLower(strings.TrimSpace(spec.Effort)); ef == "low" || ef == "medium" || ef == "high" {
		args = append(args, "-c", fmt.Sprintf(`model_reasoning_effort=%q`, ef))
	}
	validWorkDir := resolveHeadlessWorkDir(spec)
	if validWorkDir != "" {
		args = append(args, "-C", validWorkDir)
	}
	if spec.AllowFullCapabilities || spec.AllowReadOnlyTools {
		for _, d := range CollapseExtraDirs(validWorkDir, spec.ExtraDirs, 12) {
			args = append(args, "--add-dir", d)
		}
	}
	if len(spec.ImagePaths) > 0 {
		seenImg := map[string]bool{}
		imgCount := 0
		for _, p := range spec.ImagePaths {
			p = strings.TrimSpace(p)
			if p == "" || seenImg[strings.ToLower(p)] {
				continue
			}
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				seenImg[strings.ToLower(p)] = true
				args = append(args, "-i", p)
				imgCount++
				maxImgs := 6
				if spec.AllowFullCapabilities {
					maxImgs = 16
				}
				if imgCount >= maxImgs {
					break
				}
			}
		}
	}
	args = append(args, "-")
	return args, validWorkDir
}

// BuildAgyHeadlessArgs constructs official Antigravity CLI (`agy`) single-turn args.
// In read-only/isolated mode (AllowFullCapabilities=false), hard-denies shell & write tools to prevent
// unintended edits or Windows Terminal flashes. When AllowFullCapabilities=true (e.g. interactive Chat),
// unlocks full MCP, shell, file, subagent, and slash-command capabilities matching the user's native agy CLI.
func BuildAgyHeadlessArgs(spec HeadlessTurnSpec) ([]string, string) {
	args := []string{
		"--no-server",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--dangerously-skip-permissions",
	}
	if spec.AllowFullCapabilities {
		if rid := strings.TrimSpace(spec.ResumeSessionID); rid != "" {
			args = append(args, "--conversation", rid)
		}
		settingsBytes, _ := json.Marshal(map[string]any{
			"allowNonWorkspaceAccess": true,
			"statusLine":              nil,
			"title":                   nil,
		})
		args = append(args, "--settings", string(settingsBytes))
	} else {
		denyList := []string{
			"write_file(*)",
			"edit_file(*)",
			"mcp(*)",
			"invoke_subagent(*)",
			"define_subagent(*)",
			"swarm(*)",
			"run_workflow(*)",
			"schedule(*)",
			"command(*)",
		}
		if !spec.AllowReadOnlyTools {
			denyList = append(denyList, "read_file(*)", "search_web(*)")
		}
		settingsObj := map[string]any{
			"allowNonWorkspaceAccess": spec.AllowReadOnlyTools,
			"statusLine":              nil,
			"title":                   nil,
			"permissions": map[string]any{
				"deny": denyList,
			},
		}
		settingsBytes, _ := json.Marshal(settingsObj)
		if !spec.EnableSlashCommands {
			args = append(args, "--disable-slash-commands")
		}
		args = append(args, "--settings", string(settingsBytes))
	}
	model := strings.TrimSpace(spec.Model)
	if model != "" {
		args = append(args, "--model", model)
	}
	effort := strings.ToLower(strings.TrimSpace(spec.Effort))
	if !AgyModelHasExplicitEffort(model) {
		if effort == "low" || effort == "medium" || effort == "high" || effort == "xhigh" || effort == "max" {
			args = append(args, "--effort", effort)
		} else if model == "" && !spec.AllowReadOnlyTools && !spec.AllowFullCapabilities {
			args = append(args, "--effort", "low")
		}
	}
	validWorkDir := resolveHeadlessWorkDir(spec)
	if spec.AllowFullCapabilities || (spec.AllowReadOnlyTools && spec.Mode == HeadlessModePersistent) {
		for _, d := range CollapseExtraDirs(validWorkDir, spec.ExtraDirs, 4) {
			args = append(args, "--add-dir", d)
		}
	}
	return args, validWorkDir
}

// BuildCursorHeadlessSingleTurnArgs constructs official Cursor CLI single-turn args.
func BuildCursorHeadlessSingleTurnArgs(spec HeadlessTurnSpec) ([]string, string) {
	var args []string
	if spec.AllowFullCapabilities {
		args = []string{"-p", "--output-format", "text", "--force", "--approve-mcps", "--trust"}
	} else {
		args = []string{"-p", "--output-format", "text", "--mode", "ask", "--trust"}
		if spec.Mode == HeadlessModePersistent {
			args = append(args, "--approve-mcps")
		}
	}
	if m := strings.TrimSpace(spec.Model); m != "" {
		args = append(args, "--model", m)
	}
	validWorkDir := resolveHeadlessWorkDir(spec)
	if validWorkDir != "" {
		args = append(args, "--workspace", validWorkDir)
	}
	if spec.AllowFullCapabilities || spec.AllowReadOnlyTools {
		for _, d := range CollapseExtraDirs(validWorkDir, spec.ExtraDirs, 12) {
			args = append(args, "--add-dir", d)
		}
	}
	return args, validWorkDir
}

// RunHeadlessTurn executes a single-turn headless AI request through the unified internal/agents layer.
func RunHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec) (string, error) {
	if spec.Mode == "" {
		spec.Mode = HeadlessModeEphemeral
	}
	if spec.CustomAgent != nil {
		return RunCustomAgentSingleTurn(ctx, *spec.CustomAgent, spec.SystemPrompt, spec.UserPrompt, spec.Temperature)
	}
	prompt := combineHeadlessPrompts(spec.SystemPrompt, spec.UserPrompt)
	switch spec.StationID {
	case domain.StationClaude:
		return runClaudeHeadlessTurn(ctx, spec, prompt)
	case domain.StationCodex:
		return runCodexHeadlessTurn(ctx, spec, prompt)
	case domain.StationAgy:
		return runAgyHeadlessTurn(ctx, spec, prompt)
	case domain.StationCursor:
		return runCursorHeadlessTurn(ctx, spec, prompt)
	case domain.StationDeepSeekHarness:
		return runDeepSeekHarnessHeadlessTurn(ctx, spec, prompt)
	default:
		return "", fmt.Errorf("工位 %q 暂不支持无头单回合调用", spec.StationID)
	}
}

// resolveDirectWindowsCLI bypasses slow/console-prone .CMD shims on Windows when the underlying
// native binary or bundled node.exe + index.js entrypoint is present on disk.
func resolveDirectWindowsCLI(stationID domain.StationID, exePath string, args []string) (string, []string, []string) {
	exe := strings.TrimSpace(exePath)
	if runtime.GOOS != "windows" || exe == "" {
		return exe, args, nil
	}
	low := strings.ToLower(exe)
	if stationID == domain.StationClaude && strings.HasSuffix(low, ".cmd") {
		cand := filepath.Join(filepath.Dir(exe), "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe")
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand, args, nil
		}
	}
	if stationID == domain.StationCursor {
		if strings.HasSuffix(low, ".cmd") {
			// Cursor agent.CMD wraps versions\<latest>\index.js via PowerShell; invoke bundled node.exe directly.
			versionsDir := filepath.Join(filepath.Dir(exe), "versions")
			if entries, err := os.ReadDir(versionsDir); err == nil && len(entries) > 0 {
				var names []string
				for _, e := range entries {
					if e.IsDir() {
						names = append(names, e.Name())
					}
				}
				sort.Strings(names)
				for i := len(names) - 1; i >= 0; i-- {
					idxJS := filepath.Join(versionsDir, names[i], "index.js")
					if fi, err := os.Stat(idxJS); err == nil && !fi.IsDir() {
						exe = idxJS
						low = strings.ToLower(exe)
						break
					}
				}
			}
		}
		if strings.HasSuffix(low, ".js") {
			nodeExe := filepath.Join(filepath.Dir(exe), "node.exe")
			if _, err := os.Stat(nodeExe); err != nil {
				if found, err2 := exec.LookPath("node"); err2 == nil {
					nodeExe = found
				}
			}
			var extraEnv []string
			if local := os.Getenv("LOCALAPPDATA"); local != "" {
				extraEnv = append(os.Environ(), "NODE_COMPILE_CACHE="+filepath.Join(local, "cursor-compile-cache"))
			}
			return nodeExe, append([]string{exe}, args...), extraEnv
		}
	}
	return exe, args, nil
}

// runHiddenProcessStreaming starts a hidden process via sysutil.StartHiddenProcess, feeds stdin,
// streams stdout chunks in real time to onStdoutChunk (when non-nil), drains stderr concurrently,
// and kills the process immediately if ctx is canceled.
func runHiddenProcessStreaming(
	ctx context.Context,
	exe string,
	args []string,
	dir string,
	env []string,
	stdinText string,
	onStdoutChunk func([]byte),
) ([]byte, []byte, error) {
	proc, err := sysutil.StartHiddenProcess(ctx, exe, args, dir, env)
	if err != nil {
		return nil, nil, err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = proc.Kill()
		case <-done:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if proc.Stdin != nil {
			if stdinText != "" {
				_, _ = io.WriteString(proc.Stdin, stdinText)
			}
			_ = proc.Stdin.Close()
		}
	}()

	var stderrBuf bytes.Buffer
	wg.Add(1)
	go func() {
		defer wg.Done()
		if proc.Stderr != nil {
			_, _ = io.Copy(&stderrBuf, proc.Stderr)
			_ = proc.Stderr.Close()
		}
	}()

	var stdoutBuf bytes.Buffer
	if proc.Stdout != nil {
		tmp := make([]byte, 4096)
		for {
			n, rErr := proc.Stdout.Read(tmp)
			if n > 0 {
				chunk := tmp[:n]
				stdoutBuf.Write(chunk)
				if onStdoutChunk != nil {
					onStdoutChunk(chunk)
				}
			}
			if rErr != nil {
				break
			}
		}
		_ = proc.Stdout.Close()
	}

	wg.Wait()
	waitErr := proc.Wait()
	if ctx.Err() != nil {
		return stdoutBuf.Bytes(), stderrBuf.Bytes(), ctx.Err()
	}
	return stdoutBuf.Bytes(), stderrBuf.Bytes(), waitErr
}

func humanizeStreamToolName(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "工具"
	}
	if strings.HasPrefix(name, "mcp_") {
		name = strings.TrimPrefix(name, "mcp_")
	}
	switch name {
	case "read_file", "Read":
		return "读取文件"
	case "write_file", "Write":
		return "写入文件"
	case "edit_file", "Edit":
		return "编辑文件"
	case "run_command", "Bash":
		return "执行命令"
	case "search_web", "WebSearch":
		return "网页搜索"
	case "Grep", "Glob", "agy-fast_fast_batch_search":
		return "检索代码"
	case "call_mcp_tool":
		return "调用 MCP 工具"
	default:
		if len(name) > 44 {
			return name[:44] + "…"
		}
		return "调用 " + name
	}
}

// agyStreamLineParser incrementally parses Antigravity CLI `--output-format stream-json` NDJSON lines
// and invokes onPartial / onActivity / onSessionID in real time.
type agyStreamLineParser struct {
	pending        []byte
	accum          strings.Builder
	finalResult    string
	streamErr      string
	sessionID      string
	sawNonTextStep bool
	onPartial      func(string)
	onActivity     func(string)
	onSessionID    func(string)
}

func (p *agyStreamLineParser) recordSessionID(cid string) {
	cid = strings.TrimSpace(cid)
	if cid == "" || cid == p.sessionID {
		return
	}
	p.sessionID = cid
	if p.onSessionID != nil {
		p.onSessionID(cid)
	}
}

func (p *agyStreamLineParser) feed(chunk []byte) {
	p.pending = append(p.pending, chunk...)
	for {
		nl := bytes.IndexByte(p.pending, '\n')
		if nl < 0 {
			break
		}
		line := bytes.TrimSpace(p.pending[:nl])
		p.pending = p.pending[nl+1:]
		p.processLine(line)
	}
}

func (p *agyStreamLineParser) flush() {
	if line := bytes.TrimSpace(p.pending); len(line) > 0 {
		p.processLine(line)
	}
	p.pending = nil
}

func (p *agyStreamLineParser) processLine(line []byte) {
	if len(line) == 0 {
		return
	}
	var env map[string]any
	if json.Unmarshal(line, &env) != nil {
		return
	}
	if cid, _ := env["conversation_id"].(string); cid != "" {
		p.recordSessionID(cid)
	}
	if sid, _ := env["session_id"].(string); sid != "" {
		p.recordSessionID(sid)
	}
	switch env["event"] {
	case "init":
		if initObj, ok := env["init"].(map[string]any); ok {
			if cid, _ := initObj["conversation_id"].(string); cid != "" {
				p.recordSessionID(cid)
			}
		}
	case "result":
		if resObj, ok := env["result"].(map[string]any); ok {
			if cid, _ := resObj["conversation_id"].(string); cid != "" {
				p.recordSessionID(cid)
			}
			if st, _ := resObj["status"].(string); st != "" && !strings.EqualFold(st, "SUCCESS") {
				if em, _ := resObj["error"].(string); strings.TrimSpace(em) != "" {
					p.streamErr = strings.TrimSpace(em)
				} else {
					p.streamErr = fmt.Sprintf("Antigravity status=%s", st)
				}
				return
			}
			if resp, _ := resObj["response"].(string); strings.TrimSpace(resp) != "" {
				p.finalResult = strings.TrimSpace(resp)
				if p.onActivity != nil {
					p.onActivity("")
				}
				if p.onPartial != nil {
					p.onPartial(p.finalResult)
				}
			}
		}
	case "step_update":
		if su, ok := env["step_update"].(map[string]any); ok {
			if cid, _ := su["conversation_id"].(string); cid != "" {
				p.recordSessionID(cid)
			}
			stType, _ := su["step_type"].(string)
			if stType == "agent_response" {
				if delta, _ := su["text_delta"].(string); delta != "" {
					if p.sawNonTextStep && p.accum.Len() > 0 && !strings.HasSuffix(p.accum.String(), "\n") && !strings.HasPrefix(delta, "\n") {
						p.accum.WriteString("\n\n")
					}
					p.sawNonTextStep = false
					p.accum.WriteString(delta)
					if p.onActivity != nil {
						p.onActivity("")
					}
					if p.onPartial != nil {
						p.onPartial(p.accum.String())
					}
				}
			} else if stType != "" {
				p.sawNonTextStep = true
				if p.onActivity != nil {
					toolName, _ := su["tool_name"].(string)
					if toolName == "" {
						if ti, _ := su["tool_info"].(map[string]any); ti != nil {
							toolName, _ = ti["name"].(string)
						}
					}
					if toolName == "" {
						toolName, _ = su["name"].(string)
					}
					if toolName != "" {
						p.onActivity("正在" + humanizeStreamToolName(toolName) + "…")
					} else if strings.Contains(strings.ToLower(stType), "think") || strings.Contains(strings.ToLower(stType), "thought") {
						p.onActivity("正在深度思考…")
					}
				}
			}
		}
	}
}

// claudeStreamLineParser incrementally parses Claude Code `--output-format stream-json --verbose --include-partial-messages`
// NDJSON lines and emits partial assistant text, tool activity, and session_id live.
type claudeStreamLineParser struct {
	pending       []byte
	accum         strings.Builder
	finalResult   string
	streamErr     string
	sessionID     string
	sawDelta      bool
	sawToolOrTurn bool
	onPartial     func(string)
	onActivity    func(string)
	onSessionID   func(string)
}

func (p *claudeStreamLineParser) recordSessionID(sid string) {
	sid = strings.TrimSpace(sid)
	if sid == "" || sid == p.sessionID {
		return
	}
	p.sessionID = sid
	if p.onSessionID != nil {
		p.onSessionID(sid)
	}
}

func (p *claudeStreamLineParser) feed(chunk []byte) {
	p.pending = append(p.pending, chunk...)
	for {
		nl := bytes.IndexByte(p.pending, '\n')
		if nl < 0 {
			break
		}
		line := bytes.TrimSpace(p.pending[:nl])
		p.pending = p.pending[nl+1:]
		p.processLine(line)
	}
}

func (p *claudeStreamLineParser) flush() {
	if line := bytes.TrimSpace(p.pending); len(line) > 0 {
		p.processLine(line)
	}
	p.pending = nil
}

func (p *claudeStreamLineParser) processLine(line []byte) {
	if len(line) == 0 {
		return
	}
	var ev map[string]any
	if json.Unmarshal(line, &ev) != nil {
		return
	}
	if sid, _ := ev["session_id"].(string); sid != "" {
		p.recordSessionID(sid)
	}
	evType, _ := ev["type"].(string)
	switch evType {
	case "stream_event":
		inner, _ := ev["event"].(map[string]any)
		if inner == nil {
			return
		}
		innerType, _ := inner["type"].(string)
		if innerType == "content_block_delta" {
			if deltaObj, _ := inner["delta"].(map[string]any); deltaObj != nil {
				if dt, _ := deltaObj["type"].(string); dt == "text_delta" {
					if txt, _ := deltaObj["text"].(string); txt != "" {
						if p.sawToolOrTurn && p.accum.Len() > 0 && !strings.HasSuffix(p.accum.String(), "\n") && !strings.HasPrefix(txt, "\n") {
							p.accum.WriteString("\n\n")
						}
						p.sawToolOrTurn = false
						p.sawDelta = true
						p.accum.WriteString(txt)
						if p.onActivity != nil {
							p.onActivity("")
						}
						if p.onPartial != nil {
							p.onPartial(p.accum.String())
						}
					}
				}
			}
		} else if innerType == "content_block_start" {
			if cb, _ := inner["content_block"].(map[string]any); cb != nil {
				if cbType, _ := cb["type"].(string); cbType == "tool_use" {
					p.sawToolOrTurn = true
					if p.onActivity != nil {
						name, _ := cb["name"].(string)
						p.onActivity("正在" + humanizeStreamToolName(name) + "…")
					}
				}
			}
		}
	case "assistant":
		if p.sawDelta {
			return
		}
		msg, _ := ev["message"].(map[string]any)
		content, _ := msg["content"].([]any)
		var turnText strings.Builder
		for _, rawBlk := range content {
			blk, _ := rawBlk.(map[string]any)
			if blk == nil {
				continue
			}
			if bt, _ := blk["type"].(string); bt == "text" {
				if txt, _ := blk["text"].(string); txt != "" {
					turnText.WriteString(txt)
				}
			}
		}
		if s := turnText.String(); s != "" {
			if p.accum.Len() > 0 && !strings.HasSuffix(p.accum.String(), "\n") {
				p.accum.WriteString("\n\n")
			}
			p.accum.WriteString(s)
			if p.onActivity != nil {
				p.onActivity("")
			}
			if p.onPartial != nil {
				p.onPartial(p.accum.String())
			}
		}
	case "result":
		if isErr, _ := ev["is_error"].(bool); isErr {
			if em, _ := ev["result"].(string); strings.TrimSpace(em) != "" {
				p.streamErr = strings.TrimSpace(em)
			}
			return
		}
		if resStr, _ := ev["result"].(string); strings.TrimSpace(resStr) != "" {
			p.finalResult = strings.TrimSpace(resStr)
			if p.onActivity != nil {
				p.onActivity("")
			}
			if p.onPartial != nil {
				p.onPartial(p.finalResult)
			}
		}
	}
}

func claudeArgsWithStreamJSON(args []string) []string {
	out := make([]string, 0, len(args)+2)
	replaced := false
	for i := 0; i < len(args); i++ {
		if args[i] == "--output-format" && i+1 < len(args) {
			out = append(out, "--output-format", "stream-json")
			replaced = true
			i++
			continue
		}
		out = append(out, args[i])
	}
	if !replaced {
		out = append(out, "--output-format", "stream-json")
	}
	out = append(out, "--verbose", "--include-partial-messages")
	return out
}

func runClaudeHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec, prompt string) (string, error) {
	streamCb := streamTextCallbackFromCtx(ctx)
	actCb := streamActivityCallbackFromCtx(ctx)
	sessCb := nativeSessionIDCallbackFromCtx(ctx)
	args, validWorkDir := BuildClaudeHeadlessArgs(spec, false)
	if streamCb != nil || actCb != nil || sessCb != nil {
		streamArgs := claudeArgsWithStreamJSON(args)
		runExe, runArgs, _ := resolveDirectWindowsCLI(domain.StationClaude, spec.ExecutablePath, streamArgs)
		parser := &claudeStreamLineParser{onPartial: streamCb, onActivity: actCb, onSessionID: sessCb}
		out, stderrBytes, err := runHiddenProcessStreaming(ctx, runExe, runArgs, validWorkDir, nil, prompt, parser.feed)
		parser.flush()
		if parser.streamErr != "" {
			return "", errors.New(parser.streamErr)
		}
		if parser.finalResult != "" {
			return parser.finalResult, nil
		}
		if s := strings.TrimSpace(parser.accum.String()); s != "" {
			return s, nil
		}
		errLow := strings.ToLower(string(stderrBytes))
		// If this Claude CLI version does not support stream-json/include-partial-messages, fall through cleanly to text mode.
		if err != nil && !strings.Contains(errLow, "unknown option") && !strings.Contains(errLow, "unrecognized") && !strings.Contains(errLow, "stream-json") && !strings.Contains(errLow, "include-partial-messages") {
			if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
				return "", errors.New(msg)
			}
			if msg := ExtractConciseCLIError(string(out)); msg != "" {
				return "", errors.New(msg)
			}
			return "", err
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}

	runExe, runArgs, _ := resolveDirectWindowsCLI(domain.StationClaude, spec.ExecutablePath, args)
	var out, stderrBytes []byte
	var err error
	if streamCb != nil {
		var acc strings.Builder
		out, stderrBytes, err = runHiddenProcessStreaming(ctx, runExe, runArgs, validWorkDir, nil, prompt, func(chunk []byte) {
			acc.Write(chunk)
			if s := strings.TrimSpace(acc.String()); s != "" {
				streamCb(s)
			}
		})
	} else {
		out, stderrBytes, err = sysutil.RunHiddenProcess(ctx, runExe, runArgs, validWorkDir, nil, prompt)
	}
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out)), nil
	}
	errLow := strings.ToLower(string(stderrBytes))
	if err != nil && (strings.Contains(errLow, "unknown option") || strings.Contains(errLow, "unrecognized")) && !strings.Contains(errLow, "unrecognized_model") {
		legacyArgs, _ := BuildClaudeHeadlessArgs(spec, true)
		lExe, lArgs, _ := resolveDirectWindowsCLI(domain.StationClaude, spec.ExecutablePath, legacyArgs)
		out2, _, err2 := sysutil.RunHiddenProcess(ctx, lExe, lArgs, validWorkDir, nil, prompt)
		if err2 == nil && strings.TrimSpace(string(out2)) != "" {
			return strings.TrimSpace(string(out2)), nil
		}
		if err2 != nil {
			return "", err2
		}
	}
	if err != nil {
		if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
			return "", errors.New(msg)
		}
		if msg := ExtractConciseCLIError(string(out)); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func runCodexHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec, prompt string) (string, error) {
	streamCb := streamTextCallbackFromCtx(ctx)
	args, validWorkDir := BuildCodexHeadlessArgs(spec, false)
	env := CodexSandboxSafeEnv()
	var out, stderrBytes []byte
	var err error
	if streamCb != nil {
		var acc strings.Builder
		out, stderrBytes, err = runHiddenProcessStreaming(ctx, spec.ExecutablePath, args, validWorkDir, env, prompt, func(chunk []byte) {
			acc.Write(chunk)
			if s := strings.TrimSpace(acc.String()); s != "" {
				streamCb(s)
			}
		})
	} else {
		out, stderrBytes, err = sysutil.RunHiddenProcess(ctx, spec.ExecutablePath, args, validWorkDir, env, prompt)
	}
	if err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out)), nil
	}
	errLow := strings.ToLower(string(stderrBytes))
	if err != nil && ctx.Err() == nil && (strings.Contains(errLow, "ephemeral") || strings.Contains(errLow, "unexpected argument") || strings.Contains(errLow, "unknown option") || strings.Contains(errLow, "unknown field")) {
		legacyArgs, _ := BuildCodexHeadlessArgs(spec, true)
		out2, _, err2 := sysutil.RunHiddenProcess(ctx, spec.ExecutablePath, legacyArgs, validWorkDir, env, prompt)
		if err2 == nil && strings.TrimSpace(string(out2)) != "" {
			return strings.TrimSpace(string(out2)), nil
		}
		if err2 != nil {
			return "", err2
		}
	}
	if err != nil {
		if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
			return "", errors.New(msg)
		}
		if msg := ExtractConciseCLIError(string(out)); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func runAgyHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec, prompt string) (string, error) {
	streamCb := streamTextCallbackFromCtx(ctx)
	actCb := streamActivityCallbackFromCtx(ctx)
	sessCb := nativeSessionIDCallbackFromCtx(ctx)
	payload := FormatAgyStreamInput(prompt)
	args, validWorkDir := BuildAgyHeadlessArgs(spec)
	var runEnv []string
	runDir := validWorkDir
	if !spec.AllowFullCapabilities && spec.Mode != HeadlessModePersistent {
		if isoEnv, isoDir, cleanup := agyIsolatedMCPEnvWithDir(); len(isoEnv) > 0 {
			runEnv = isoEnv
			if isoDir != "" {
				// Run ephemeral agy inside the empty isolated dir so it skips scanning huge repos
				// and skips loading heavy workspace AGENTS.md / codex-steering rule packs (saving 60-90s).
				runDir = isoDir
			}
			defer cleanup()
		}
	} else {
		baseEnv := os.Environ()
		runEnv = make([]string, 0, len(baseEnv)+3)
		for _, kv := range baseEnv {
			if eq := strings.IndexByte(kv, '='); eq > 0 {
				ku := strings.ToUpper(kv[:eq])
				if ku == "ORCA_AGENT_HOOK_PORT" || ku == "ORCA_AGENT_HOOK_TOKEN" || ku == "ORCA_PANE_KEY" || ku == "ORCA_AGENT_HOOK_ENDPOINT" {
					continue
				}
			}
			runEnv = append(runEnv, kv)
		}
		runEnv = append(runEnv, "AGY_CLI_DISABLE_AUTO_UPDATE=true", "DISABLE_AUTOUPDATER=1", "DISABLE_AUTO_UPDATE=true")
	}

	parser := &agyStreamLineParser{onPartial: streamCb, onActivity: actCb, onSessionID: sessCb}
	var stderrBytes []byte
	var err error
	if streamCb != nil || actCb != nil || sessCb != nil {
		_, stderrBytes, err = runHiddenProcessStreaming(ctx, spec.ExecutablePath, args, runDir, runEnv, payload, parser.feed)
	} else {
		var out []byte
		out, stderrBytes, err = sysutil.RunHiddenProcess(ctx, spec.ExecutablePath, args, runDir, runEnv, payload)
		parser.feed(out)
	}
	parser.flush()

	if parser.streamErr != "" {
		return "", errors.New(parser.streamErr)
	}
	if parser.finalResult != "" {
		return parser.finalResult, nil
	}
	if s := strings.TrimSpace(parser.accum.String()); s != "" {
		return s, nil
	}
	if err != nil {
		if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
		return "", errors.New(msg)
	}
	return "", errors.New("Antigravity 未返回有效响应")
}

func runCursorHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec, prompt string) (string, error) {
	streamCb := streamTextCallbackFromCtx(ctx)
	args, validWorkDir := BuildCursorHeadlessSingleTurnArgs(spec)
	runExe, runArgs, runEnv := resolveDirectWindowsCLI(domain.StationCursor, spec.ExecutablePath, args)
	var out, stderrBytes []byte
	var err error
	if streamCb != nil {
		var acc strings.Builder
		out, stderrBytes, err = runHiddenProcessStreaming(ctx, runExe, runArgs, validWorkDir, runEnv, prompt, func(chunk []byte) {
			acc.Write(chunk)
			if s := strings.TrimSpace(acc.String()); s != "" {
				streamCb(s)
			}
		})
	} else {
		out, stderrBytes, err = sysutil.RunHiddenProcess(ctx, runExe, runArgs, validWorkDir, runEnv, prompt)
	}
	if err != nil {
		if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func runDeepSeekHarnessHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec, prompt string) (string, error) {
	streamCb := streamTextCallbackFromCtx(ctx)
	ov := spec.StationOverride
	if m := strings.TrimSpace(spec.Model); m != "" {
		ov.DefaultModel = m
	}
	args := []string{"--profile", "headless"}
	if m := strings.TrimSpace(ov.DefaultModel); m != "" {
		args = append(args, "--model", m)
	}
	env := os.Environ()
	if k := strings.TrimSpace(ov.APIKey); k != "" {
		env = append(env, "DEEPSEEK_API_KEY="+k)
	}
	if b := strings.TrimSpace(ov.BaseURL); b != "" {
		env = append(env, "DEEPSEEK_BASE_URL="+b)
	}
	if m := strings.TrimSpace(ov.DefaultModel); m != "" {
		env = append(env, "DEEPSEEK_MODEL="+m)
	}
	wd := resolveHeadlessWorkDir(spec)
	var out, stderrBytes []byte
	var err error
	if streamCb != nil {
		var acc strings.Builder
		out, stderrBytes, err = runHiddenProcessStreaming(ctx, spec.ExecutablePath, args, wd, env, prompt, func(chunk []byte) {
			acc.Write(chunk)
			if s := strings.TrimSpace(acc.String()); s != "" {
				streamCb(s)
			}
		})
	} else {
		out, stderrBytes, err = sysutil.RunHiddenProcess(ctx, spec.ExecutablePath, args, wd, env, prompt)
	}
	if err != nil {
		if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
