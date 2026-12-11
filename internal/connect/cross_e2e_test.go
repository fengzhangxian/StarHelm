package connect

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/relay"
	"starhelm/internal/store"
)

// TestCrossLanguageGoRelayDesktopToTypeScriptMobileE2E runs the REAL TypeScript Expo mobile
// crypto + transport stack (`mobile/src/crypto/e2ee.ts` + `mobile/src/transport/client.ts`)
// against a REAL Go Stateless Relay + REAL Go Desktop Remote Bridge end-to-end.
func TestCrossLanguageGoRelayDesktopToTypeScriptMobileE2E(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not found")
	}
	mobileDir := filepath.Clean(filepath.Join("..", "..", "mobile"))
	if _, err := os.Stat(filepath.Join(mobileDir, "node_modules")); err != nil {
		t.Skip("mobile/node_modules not installed")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	_, err = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		feats := s.EffectiveFeatures()
		feats.CodeReview = true
		s.Features = &feats
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Workstation-E2E"
		cc.RelayURL = relayHTTP.URL
		cc.AllowLAN = false
		cc.AllowTailscale = false
		cc.AllowRelay = true
		cc.PreferredPort = 19989
		s.Connect = &cc
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	mgr := NewManager(Options{
		Store: st,
		RPCFn: func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
			switch action {
			case "createLocalTask":
				return map[string]any{"id": "mob_task_99", "title": "手机新建任务"}, nil
			case "listCodeReviews":
				return map[string]any{"items": []map[string]any{{"id": "cr_1", "repoName": "bffoona", "localId": "245"}}}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
		SnapFn: func(ctx context.Context) (domain.Snapshot, error) {
			cfg, _ := st.LoadSettings(ctx)
			return domain.Snapshot{
				Settings: cfg,
				Stations: []domain.StationProbe{
					{ID: domain.StationClaude, Name: "Claude Code", Ready: true, AvailableModels: []string{"claude-sonnet-4"}},
				},
				Tasks: []domain.Task{
					{ID: "t_cross_1", Title: "联调任务", Status: domain.StatusNeedsMe, Summary: "等待审批"},
				},
			}, nil
		},
	})
	defer mgr.Close()
	go mgr.RunLoop(ctx)

	waitUntil(t, 5*time.Second, func() bool {
		return mgr.Status(ctx).RelayConnected && relaySrv.HostsOnline() == 1
	}, "desktop connected to relay for cross-language E2E")

	pairSess, err := mgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	time.Sleep(120 * time.Millisecond)

	// Tiny control harness so Node driver can trigger desktop terminal burst + device revocation mid-test
	ctrlMux := http.NewServeMux()
	ctrlMux.HandleFunc("/emit", func(w http.ResponseWriter, r *http.Request) {
		mgr.BroadcastDesktopEvent("task:screen", map[string]any{"taskId": "t_cross_1", "screen": "frame-1"})
		mgr.BroadcastDesktopEvent("task:screen", map[string]any{"taskId": "t_cross_1", "screen": "coalesced-final-frame"})
		w.WriteHeader(http.StatusOK)
	})
	ctrlMux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = mgr.RevokeDevice(ctx, r.URL.Query().Get("deviceId"))
		w.WriteHeader(http.StatusOK)
	})
	ctrlSrv := httptest.NewServer(ctrlMux)
	defer ctrlSrv.Close()

	cmd := exec.CommandContext(ctx, "node", "--experimental-strip-types", filepath.Join("tests", "cross_e2e_driver.ts"))
	cmd.Dir = mobileDir
	cmd.Env = append(os.Environ(),
		"STARHELM_E2E_PAIR_URI="+pairSess.PairURI,
		"STARHELM_E2E_RELAY_URL="+relayHTTP.URL,
		"STARHELM_E2E_TRIGGER_URL="+ctrlSrv.URL,
	)
	out, err := cmd.CombinedOutput()
	t.Logf("Cross-language E2E output:\n%s", string(out))
	if err != nil || !strings.Contains(string(out), "CROSS_E2E_PASS") {
		t.Fatalf("cross-language Go<->TS E2E failed: %v", err)
	}
}
