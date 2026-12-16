package agents

import (
	"encoding/json"
	"slices"
	"testing"

	"starhelm/internal/domain"
)

func TestBuildAgyHeadlessArgsDeniesShellCommands(t *testing.T) {
	extractDeny := func(args []string) []string {
		t.Helper()
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--settings" {
				var obj struct {
					Permissions struct {
						Deny []string `json:"deny"`
					} `json:"permissions"`
				}
				if err := json.Unmarshal([]byte(args[i+1]), &obj); err != nil {
					t.Fatalf("unmarshal --settings: %v", err)
				}
				return obj.Permissions.Deny
			}
		}
		t.Fatalf("missing --settings flag in args: %v", args)
		return nil
	}

	argsRO, _ := BuildAgyHeadlessArgs(HeadlessTurnSpec{
		StationID:          domain.StationAgy,
		Mode:               HeadlessModeEphemeral,
		AllowReadOnlyTools: true,
	})
	denyRO := extractDeny(argsRO)
	if !slices.Contains(denyRO, "command(*)") {
		t.Fatalf("expected command(*) denied in read-only headless agy args to prevent Windows Terminal flashes, got: %v", denyRO)
	}
	if slices.Contains(denyRO, "read_file(*)") {
		t.Fatalf("expected read_file(*) kept available when AllowReadOnlyTools=true, got: %v", denyRO)
	}

	argsNoTools, _ := BuildAgyHeadlessArgs(HeadlessTurnSpec{
		StationID:          domain.StationAgy,
		Mode:               HeadlessModeEphemeral,
		AllowReadOnlyTools: false,
	})
	denyNoTools := extractDeny(argsNoTools)
	if !slices.Contains(denyNoTools, "command(*)") || !slices.Contains(denyNoTools, "read_file(*)") {
		t.Fatalf("expected both command(*) and read_file(*) denied when AllowReadOnlyTools=false, got: %v", denyNoTools)
	}
}

func TestAgyIsolatedMCPEnvDisablesAutoUpdate(t *testing.T) {
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "")
	env, cleanup := AgyIsolatedMCPEnv()
	defer cleanup()
	if !slices.Contains(env, "AGY_CLI_DISABLE_AUTO_UPDATE=true") {
		t.Fatalf("expected AGY_CLI_DISABLE_AUTO_UPDATE=true in AgyIsolatedMCPEnv to stop agy --bg-updater Windows Terminal flashes, got: %v", env)
	}
}
