package store

import (
	"context"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave47UpsertPairedMobileDeviceRekeyAndCrossConflict(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()

	// 1. Initial pairing of device dev-1 with pk-old.
	devV1 := domain.PairedMobileDevice{
		ID:           "dev-1",
		Name:         "My Phone v1",
		Role:         "mobile",
		DevicePubKey: "pk-old",
		Fingerprint:  "fp-old",
		PairedAt:     now,
	}
	if err := st.UpsertPairedMobileDevice(ctx, devV1); err != nil {
		t.Fatalf("initial upsert: %v", err)
	}

	// Warm the paired-devices cache before re-keying.
	gotOld, err := st.GetPairedMobileDeviceByPubKey(ctx, "pk-old")
	if err != nil || gotOld == nil || gotOld.ID != "dev-1" {
		t.Fatalf("expected pk-old cached, got %+v err=%v", gotOld, err)
	}

	// 2. Re-key same ID (dev-1) with a NEW public key (pk-new).
	// Previously this failed with SQLite PRIMARY KEY conflict on id!
	devV2 := domain.PairedMobileDevice{
		ID:           "dev-1",
		Name:         "My Phone v2 (rekeyed)",
		Role:         "mobile",
		DevicePubKey: "  pk-new  ",
		Fingerprint:  "fp-new",
		PairedAt:     now.Add(time.Minute),
	}
	if err := st.UpsertPairedMobileDevice(ctx, devV2); err != nil {
		t.Fatalf("re-key upsert (same id, new pubKey) failed: %v", err)
	}

	// Old key must be gone and new key must resolve cleanly with trimmed pubKey.
	if stale, err := st.GetPairedMobileDeviceByPubKey(ctx, "pk-old"); err != nil || stale != nil {
		t.Fatalf("expected old pubKey evicted after re-key, got %+v err=%v", stale, err)
	}
	gotNew, err := st.GetPairedMobileDeviceByPubKey(ctx, "pk-new")
	if err != nil || gotNew == nil {
		t.Fatalf("expected pk-new lookup to succeed, got %+v err=%v", gotNew, err)
	}
	if gotNew.ID != "dev-1" || gotNew.Name != "My Phone v2 (rekeyed)" || gotNew.DevicePubKey != "pk-new" || gotNew.Fingerprint != "fp-new" {
		t.Fatalf("unexpected re-keyed device: %+v", gotNew)
	}
	all, err := st.ListPairedMobileDevices(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("expected 1 paired device after re-key, got %d (%+v) err=%v", len(all), all, err)
	}

	// 3. Reassign existing pubKey (pk-new) to a new ID (dev-2).
	devReID := domain.PairedMobileDevice{
		ID:           "dev-2",
		Name:         "My Phone v3 (new id)",
		Role:         "desktop_peer",
		DevicePubKey: "pk-new",
		Fingerprint:  "fp-new",
		PairedAt:     now.Add(2 * time.Minute),
	}
	if err := st.UpsertPairedMobileDevice(ctx, devReID); err != nil {
		t.Fatalf("re-id upsert (new id, same pubKey) failed: %v", err)
	}
	all, err = st.ListPairedMobileDevices(ctx)
	if err != nil || len(all) != 1 || all[0].ID != "dev-2" || all[0].Role != "desktop_peer" {
		t.Fatalf("expected single device dev-2 after re-id, got %+v err=%v", all, err)
	}

	// 4. Cross-conflict: two distinct rows (dev-2/pk-new and dev-3/pk-3), then upsert (dev-2/pk-3)
	// which collides with row 1 on id AND row 2 on device_pub_key simultaneously.
	dev3 := domain.PairedMobileDevice{
		ID:           "dev-3",
		Name:         "Peer Desktop",
		Role:         "desktop_peer",
		DevicePubKey: "pk-3",
		Fingerprint:  "fp-3",
		PairedAt:     now.Add(3 * time.Minute),
	}
	if err := st.UpsertPairedMobileDevice(ctx, dev3); err != nil {
		t.Fatalf("insert dev-3: %v", err)
	}
	cross := domain.PairedMobileDevice{
		ID:           "dev-2",
		Name:         "Reconciled Peer",
		Role:         "desktop_peer",
		DevicePubKey: "pk-3",
		Fingerprint:  "fp-3-reconciled",
		PairedAt:     now.Add(4 * time.Minute),
	}
	if err := st.UpsertPairedMobileDevice(ctx, cross); err != nil {
		t.Fatalf("cross-conflict upsert (collides on both id and device_pub_key) failed: %v", err)
	}
	if stale, err := st.GetPairedMobileDeviceByPubKey(ctx, "pk-new"); err != nil || stale != nil {
		t.Fatalf("expected pk-new evicted on cross-conflict, got %+v err=%v", stale, err)
	}
	gotCross, err := st.GetPairedMobileDeviceByPubKey(ctx, "pk-3")
	if err != nil || gotCross == nil || gotCross.ID != "dev-2" || gotCross.Fingerprint != "fp-3-reconciled" {
		t.Fatalf("expected reconciled dev-2/pk-3, got %+v err=%v", gotCross, err)
	}
	all, err = st.ListPairedMobileDevices(ctx)
	if err != nil || len(all) != 1 || all[0].ID != "dev-2" || all[0].DevicePubKey != "pk-3" {
		t.Fatalf("expected 1 reconciled row after cross-conflict, got %+v err=%v", all, err)
	}
}
