package sources

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestUnifiedHelperAIPolishAndTriageWithCustomAgents(t *testing.T) {
	polishSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"收到，这个问题我今天下午 5 点前修复并同步大家。"}}]}`)
	}))
	defer polishSrv.Close()

	triageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"content":[{"type":"text","text":"{\"action\":\"create\",\"title\":\"排查登录超时\",\"priority\":3,\"reason\":\"明确指派排查\"}"}]}`)
	}))
	defer triageSrv.Close()

	cfg := domain.DefaultSettings()
	cfg.CustomAgents = []domain.CustomAgentConfig{
		{
			ID:       "fast_polish",
			Name:     "快润色助手",
			Protocol: "openai",
			BaseURL:  polishSrv.URL + "/v1",
			APIKey:   "k1",
			Model:    "deepseek-chat",
			Enabled:  true,
		},
		{
			ID:       "anth_triage",
			Name:     "研判 Claude",
			Protocol: "anthropic",
			BaseURL:  triageSrv.URL,
			APIKey:   "k2",
			Model:    "claude-sonnet-4-6",
			Enabled:  true,
		},
	}
	cfg.DingTalkAgentStation = "custom:anth_triage"

	// 1. Reply polish with per-request engine override targeting OpenAI custom agent
	res, err := PolishDingTalkReply(context.Background(), cfg, nil, domain.PolishReplyRequest{
		Draft:  "下午修好",
		Style:  "professional",
		Engine: "custom:fast_polish",
	}, nil)
	if err != nil {
		t.Fatalf("PolishDingTalkReply failed: %v", err)
	}
	if res.Fallback || !strings.Contains(res.Reply, "今天下午 5 点前") || !strings.Contains(res.Engine, "快润色助手") {
		t.Fatalf("unexpected polish result: %+v", res)
	}

	// 2. DingTalk triage routed to Anthropic custom agent via DingTalkAgentStation
	dec, engine, err := TriageDingTalkWithAgent(context.Background(), cfg, nil, DingTalkTriageInput{
		EventKind: "at-me",
		Meta: DingTalkEventMeta{
			Sender:   "张三",
			ConvName: "研发群",
			Text:     "麻烦排查下登录超时问题",
		},
	})
	if err != nil {
		t.Fatalf("TriageDingTalkWithAgent failed: %v", err)
	}
	if dec.Action != "create" || dec.Title != "排查登录超时" || !strings.Contains(engine, "研判 Claude") {
		t.Fatalf("unexpected triage decision: dec=%+v engine=%q", dec, engine)
	}
}

func TestCodexHeadlessArgsApprovalNeverMultiRepoAndModelOverride(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	imgFile := filepath.Join(dirA, "shot.png")
	if err := os.WriteFile(imgFile, []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}

	args, wd := buildCodexHeadlessArgs(HelperAIOptions{
		Model:              "gpt-6.2-sol",
		Effort:             "high",
		WorkDir:            dirA,
		AllowReadOnlyTools: true,
		AddDirs:            []string{dirA, dirB},
		ImagePaths:         []string{imgFile},
	}, false)
	if wd != dirA {
		t.Fatalf("expected validWorkDir=%q, got %q", dirA, wd)
	}
	for _, want := range []string{
		"exec", "--skip-git-repo-check", "--ephemeral",
		"-s", "read-only",
		"-c", `approval_policy="never"`,
		"-c", "features.hooks=false",
		"-m", "gpt-6.2-sol",
		"-c", `model_reasoning_effort="high"`,
		"-C", dirA,
		"--add-dir", dirB,
		"-i", imgFile,
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("expected codex args to contain %q, got %v", want, args)
		}
	}
	if runtime.GOOS == "windows" {
		env := codexSandboxSafeEnv()
		for _, kv := range env {
			if strings.HasPrefix(strings.ToUpper(kv), "PATH=") && strings.Contains(strings.ToLower(kv), `microsoft\windowsapps`) {
				t.Fatalf("expected WindowsApps stripped from codex sandbox PATH, got %s", kv)
			}
		}
	}
}

func TestOfficialAgyArgsAvoidsModelEffortConflictAndMountsAddDirs(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()

	// 1. Model with built-in effort suffix (-high) MUST NOT receive --effort (prevents agy exit status 1 conflict).
	argsHigh, wd := buildOfficialAgyArgs(HelperAIOptions{
		Model:              "gemini-4-neon-high",
		Effort:             "medium",
		WorkDir:            dirA,
		AllowReadOnlyTools: true,
		AddDirs:            []string{dirA, dirB},
	})
	if wd != dirA {
		t.Fatalf("expected validWorkDir=%q, got %q", dirA, wd)
	}
	if slices.Contains(argsHigh, "--effort") {
		t.Fatalf("expected no --effort when model already has -high suffix, got %v", argsHigh)
	}
	if !slices.Contains(argsHigh, "--model") || !slices.Contains(argsHigh, "gemini-4-neon-high") || !slices.Contains(argsHigh, "--add-dir") || !slices.Contains(argsHigh, dirB) {
		t.Fatalf("expected --model and --add-dir in agy args, got %v", argsHigh)
	}

	// 2. Base model without effort suffix DOES honor explicit --effort.
	argsBase, _ := buildOfficialAgyArgs(HelperAIOptions{
		Model:  "gemini-4-neon",
		Effort: "high",
	})
	if !slices.Contains(argsBase, "--effort") || !slices.Contains(argsBase, "high") {
		t.Fatalf("expected explicit --effort high for base model, got %v", argsBase)
	}

	// 3. agyIsolatedMCPEnv isolates USERPROFILE/HOME into a clean temp dir and cleans it up.
	isoEnv, cleanup := agyIsolatedMCPEnv()
	defer cleanup()
	if len(isoEnv) == 0 {
		t.Fatalf("expected non-empty agyIsolatedMCPEnv")
	}
	foundIso := false
	for _, kv := range isoEnv {
		if strings.HasPrefix(strings.ToUpper(kv), "USERPROFILE=") && strings.Contains(kv, "starhelm-agy-iso-") {
			foundIso = true
		}
	}
	if !foundIso {
		t.Fatalf("expected USERPROFILE isolated to temp dir in agyIsolatedMCPEnv")
	}

	// 4. extractConciseCLIError surfaces real actionable CLI error line instead of bare exit status 1.
	gotErr := extractConciseCLIError("some info\nError: Authentication required. Please run 'agent login' first.\n")
	if !strings.Contains(gotErr, "Authentication required") {
		t.Fatalf("expected concise auth error, got %q", gotErr)
	}
}
