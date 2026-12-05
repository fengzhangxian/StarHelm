package store

import (
	"testing"

	"starhelm/internal/domain"
)

func TestDecodeAppSettingsLegacyMigrationAndFreshInstall(t *testing.T) {
	// Fresh install (no kv_settings row yet) -> onboardingPending (false)
	fresh, err := decodeAppSettings(false, "")
	if err != nil {
		t.Fatalf("decodeAppSettings fresh: %v", err)
	}
	if fresh.OnboardingCompleted {
		t.Fatalf("expected fresh install OnboardingCompleted=false")
	}

	// Pre-upgrade legacy row (has JSON but lacks roleProfile & onboardingCompleted) -> seamless RoleDev + OnboardingCompleted=true
	legacy, err := decodeAppSettings(true, `{"themeId":"carbon-slate","maxConcurrency":4}`)
	if err != nil {
		t.Fatalf("decodeAppSettings legacy: %v", err)
	}
	if legacy.RoleProfile != domain.RoleDev || !legacy.OnboardingCompleted || legacy.Features == nil || !legacy.Features.CLIStations || !legacy.Features.GitWorkbench {
		t.Fatalf("expected seamless RoleDev migration for legacy user, got role=%s onboard=%v feats=%+v", legacy.RoleProfile, legacy.OnboardingCompleted, legacy.Features)
	}

	// Explicit new user who chose ops & completed onboarding -> preserved verbatim
	ops, err := decodeAppSettings(true, `{"roleProfile":"ops","onboardingCompleted":true}`)
	if err != nil {
		t.Fatalf("decodeAppSettings ops: %v", err)
	}
	if ops.RoleProfile != domain.RoleOps || !ops.OnboardingCompleted || ops.Features == nil || ops.Features.CLIStations || !ops.Features.CloudAIStation {
		t.Fatalf("expected ops role preserved, got role=%s onboard=%v feats=%+v", ops.RoleProfile, ops.OnboardingCompleted, ops.Features)
	}
}
