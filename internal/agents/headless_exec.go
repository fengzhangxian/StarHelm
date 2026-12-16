package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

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
	PermissionMode     domain.PermissionMode
	Mode                HeadlessMode
	AllowReadOnlyTools  bool
	EnableSlashCommands bool
	StationOverride     domain.StationOverride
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
	if wd == "" && spec.AllowReadOnlyTools && len(spec.ExtraDirs) > 0 {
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

// BuildClaudeHeadlessArgs constructs official Claude Code single-turn print args for both ephemeral & persistent modes.
func BuildClaudeHeadlessArgs(spec HeadlessTurnSpec, legacy bool) ([]string, string) {
	validWorkDir := resolveHeadlessWorkDir(spec)
	if legacy {
		args := []string{"-p", "--output-format", "text", "--dangerously-skip-permissions"}
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "--model", m)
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
		if spec.AllowReadOnlyTools {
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
	if spec.Mode != HeadlessModePersistent {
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

// BuildCodexHeadlessArgs constructs official `codex exec` read-only single-turn args.
func BuildCodexHeadlessArgs(spec HeadlessTurnSpec, legacy bool) ([]string, string) {
	args := []string{"exec", "--skip-git-repo-check"}
	if !legacy && spec.Mode != HeadlessModePersistent {
		args = append(args, "--ephemeral")
	}
	args = append(args, "-s", "read-only", "-c", `approval_policy="never"`)
	if !legacy && spec.Mode != HeadlessModePersistent {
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
	if spec.AllowReadOnlyTools {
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
				if imgCount >= 6 {
					break
				}
			}
		}
	}
	args = append(args, "-")
	return args, validWorkDir
}

// BuildAgyHeadlessArgs constructs official Antigravity CLI (`agy`) read-only single-turn args.
// Uses `--dangerously-skip-permissions` + `--settings` hard-deny: allows native in-process `read_file`
// when AllowReadOnlyTools=true while hard-denying `command(*)` (matching Claude's `--tools Read,Grep,Glob`)
// so read-only Code Review / AI Split turns never spawn PowerShell/cmd.exe (which triggers Windows 11
// Default Terminal COM handoff flashing visible black Windows Terminal windows on WinSta0\Default).
func BuildAgyHeadlessArgs(spec HeadlessTurnSpec) ([]string, string) {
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
		"permissions": map[string]any{
			"deny": denyList,
		},
	}
	settingsBytes, _ := json.Marshal(settingsObj)
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--dangerously-skip-permissions",
	}
	if !spec.EnableSlashCommands {
		args = append(args, "--disable-slash-commands")
	}
	args = append(args, "--settings", string(settingsBytes))
	model := strings.TrimSpace(spec.Model)
	if model != "" {
		args = append(args, "--model", model)
	}
	effort := strings.ToLower(strings.TrimSpace(spec.Effort))
	if !AgyModelHasExplicitEffort(model) {
		if effort == "low" || effort == "medium" || effort == "high" || effort == "xhigh" || effort == "max" {
			args = append(args, "--effort", effort)
		} else if model == "" && !spec.AllowReadOnlyTools {
			args = append(args, "--effort", "low")
		}
	}
	validWorkDir := resolveHeadlessWorkDir(spec)
	// In ephemeral mode, allowNonWorkspaceAccess=true already lets agy read/rg any listed repository path directly
	// without scanning huge multi-repo trees or loading workspace AGENTS.md rule packs; only mount --add-dir in persistent mode.
	if spec.AllowReadOnlyTools && spec.Mode == HeadlessModePersistent {
		for _, d := range CollapseExtraDirs(validWorkDir, spec.ExtraDirs, 4) {
			args = append(args, "--add-dir", d)
		}
	}
	return args, validWorkDir
}

// BuildCursorHeadlessSingleTurnArgs constructs official Cursor CLI read-only single-turn args.
func BuildCursorHeadlessSingleTurnArgs(spec HeadlessTurnSpec) ([]string, string) {
	args := []string{"-p", "--output-format", "text", "--mode", "ask", "--trust"}
	if spec.Mode == HeadlessModePersistent {
		args = append(args, "--approve-mcps")
	}
	if m := strings.TrimSpace(spec.Model); m != "" {
		args = append(args, "--model", m)
	}
	validWorkDir := resolveHeadlessWorkDir(spec)
	if validWorkDir != "" {
		args = append(args, "--workspace", validWorkDir)
	}
	if spec.AllowReadOnlyTools {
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

func runClaudeHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec, prompt string) (string, error) {
	args, validWorkDir := BuildClaudeHeadlessArgs(spec, false)
	runExe, runArgs, _ := resolveDirectWindowsCLI(domain.StationClaude, spec.ExecutablePath, args)
	out, stderrBytes, err := sysutil.RunHiddenProcess(ctx, runExe, runArgs, validWorkDir, nil, prompt)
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
	args, validWorkDir := BuildCodexHeadlessArgs(spec, false)
	env := CodexSandboxSafeEnv()
	out, stderrBytes, err := sysutil.RunHiddenProcess(ctx, spec.ExecutablePath, args, validWorkDir, env, prompt)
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
	payload := FormatAgyStreamInput(prompt)
	args, validWorkDir := BuildAgyHeadlessArgs(spec)
	var runEnv []string
	runDir := validWorkDir
	if spec.Mode != HeadlessModePersistent {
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
		runEnv = append(os.Environ(), "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	}
	out, stderrBytes, err := sysutil.RunHiddenProcess(ctx, spec.ExecutablePath, args, runDir, runEnv, payload)
	var finalResp strings.Builder
	var streamErr string
	for _, rawLine := range bytes.Split(out, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		var env map[string]any
		if json.Unmarshal(line, &env) != nil {
			continue
		}
		switch env["event"] {
		case "result":
			if resObj, ok := env["result"].(map[string]any); ok {
				if st, _ := resObj["status"].(string); st != "" && !strings.EqualFold(st, "SUCCESS") {
					if em, _ := resObj["error"].(string); strings.TrimSpace(em) != "" {
						streamErr = strings.TrimSpace(em)
					} else {
						streamErr = fmt.Sprintf("Antigravity status=%s", st)
					}
					continue
				}
				if resp, _ := resObj["response"].(string); strings.TrimSpace(resp) != "" {
					return strings.TrimSpace(resp), nil
				}
			}
		case "step_update":
			if su, ok := env["step_update"].(map[string]any); ok {
				if su["step_type"] == "agent_response" {
					if delta, _ := su["text_delta"].(string); delta != "" {
						finalResp.WriteString(delta)
					}
				}
			}
		}
	}
	if streamErr != "" {
		return "", errors.New(streamErr)
	}
	if err != nil {
		if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	if s := strings.TrimSpace(finalResp.String()); s != "" {
		return s, nil
	}
	if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
		return "", errors.New(msg)
	}
	return "", errors.New("Antigravity 未返回有效响应")
}

func runCursorHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec, prompt string) (string, error) {
	args, validWorkDir := BuildCursorHeadlessSingleTurnArgs(spec)
	runExe, runArgs, runEnv := resolveDirectWindowsCLI(domain.StationCursor, spec.ExecutablePath, args)
	out, stderrBytes, err := sysutil.RunHiddenProcess(ctx, runExe, runArgs, validWorkDir, runEnv, prompt)
	if err != nil {
		if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func runDeepSeekHarnessHeadlessTurn(ctx context.Context, spec HeadlessTurnSpec, prompt string) (string, error) {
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
	out, stderrBytes, err := sysutil.RunHiddenProcess(ctx, spec.ExecutablePath, args, wd, env, prompt)
	if err != nil {
		if msg := ExtractConciseCLIError(string(stderrBytes)); msg != "" {
			return "", errors.New(msg)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
