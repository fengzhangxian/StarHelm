package agents

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"

	"starhelm/internal/domain"
)

// DeepSeekHarnessRunner integrates DeepSeek Harness (`dsh`), defaulting to `dsh --profile acp`
// (bidirectional JSON-RPC ACP over stdio) and supporting `headless` or custom user profiles,
// while reusing local `dsh` config by default with optional per-station key/baseURL/model overrides.
type DeepSeekHarnessRunner struct{}

func (d *DeepSeekHarnessRunner) StationID() domain.StationID { return domain.StationDeepSeekHarness }

func (d *DeepSeekHarnessRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if strings.TrimSpace(spec.ExecutablePath) == "" {
		return nil, errors.New("DeepSeek Harness (dsh) 未就绪，请先安装并确保 dsh 在 PATH 中")
	}
	if ShouldUseNativePTY(domain.StationDeepSeekHarness, spec.StationOverride.LaunchMode) {
		return startPTYSession(spec, emit)
	}

	launchMode := strings.ToLower(strings.TrimSpace(spec.StationOverride.LaunchMode))
	if launchMode == "" {
		launchMode = "acp"
	}
	profile := strings.TrimSpace(spec.StationOverride.Profile)

	// Default ACP mode (or custom profile explicitly containing "acp")
	if launchMode == "acp" || (launchMode == "custom" && strings.Contains(strings.ToLower(profile), "acp")) {
		useProfile := "acp"
		if launchMode == "custom" && profile != "" {
			useProfile = profile
		}
		return startACPSession(spec, func(cCtx context.Context, sp RunSpec) *exec.Cmd {
			args := []string{"--profile", useProfile}
			if strings.TrimSpace(sp.CustomArgs) != "" {
				args = append(args, splitCustomArgs(sp.CustomArgs)...)
			}
			cmd := exec.CommandContext(cCtx, sp.ExecutablePath, args...)
			cmd.Env = buildDeepSeekHarnessEnv(sp)
			return cmd
		}, emit)
	}

	// Headless or non-ACP custom profile mode via streamSession (stateless per invocation).
	useProfile := "headless"
	if launchMode == "custom" && profile != "" {
		useProfile = profile
	}
	sess := &streamSession{
		spec:             spec,
		emit:             emit,
		detachable:       false,
		running:          true,
		customLineParser: parseDeepSeekHeadlessLine,
		buildCmd: func(cCtx context.Context, sp RunSpec, resumeID string) *exec.Cmd {
			args := []string{"--profile", useProfile}
			if m := strings.TrimSpace(sp.Model); m != "" {
				args = append(args, "--model", m)
			}
			if strings.TrimSpace(sp.CustomArgs) != "" {
				args = append(args, splitCustomArgs(sp.CustomArgs)...)
			}
			cmd := exec.CommandContext(cCtx, sp.ExecutablePath, args...)
			cmd.Env = buildDeepSeekHarnessEnv(sp)
			return cmd
		},
	}
	// Non-ACP headless profile is stateless per invocation, so always send full prompt context.
	go sess.runTurn(context.Background(), spec.Prompt, "")
	return sess, nil
}

func parseDeepSeekHeadlessLine(s *streamSession, line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return true
	}
	s.mu.Lock()
	if s.summary.Len() < 64*1024 {
		if s.summary.Len() > 0 {
			s.summary.WriteByte('\n')
		}
		s.summary.WriteString(trimmed)
	}
	s.mu.Unlock()
	s.emitStep("OUT", truncateMarkdown(trimmed, 4000), "", line)
	return true
}

// buildDeepSeekHarnessEnv inherits the user's local environment (so existing dsh config/keys work out of the box)
// and layers optional StarHelm station overrides strictly onto the child process.
func buildDeepSeekHarnessEnv(spec RunSpec) []string {
	env := os.Environ()
	ov := spec.StationOverride
	if key := strings.TrimSpace(ov.APIKey); key != "" {
		env = append(env, "DEEPSEEK_API_KEY="+key)
	}
	if base := strings.TrimSpace(ov.BaseURL); base != "" {
		env = append(env, "DEEPSEEK_BASE_URL="+base)
	}
	model := strings.TrimSpace(spec.Model)
	if model == "" {
		model = strings.TrimSpace(ov.DefaultModel)
	}
	if model != "" {
		env = append(env, "DEEPSEEK_MODEL="+model)
	}
	return env
}
