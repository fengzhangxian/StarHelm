package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"starhelm/internal/domain"
)

// GetConnectHostIdentity loads the persisted desktop Ed25519 identity (nil, nil if not initialized yet).
func (s *Store) GetConnectHostIdentity(ctx context.Context) (*domain.ConnectHostIdentity, error) {
	var raw string
	err := s.rdb().QueryRowContext(ctx, `SELECT payload_json FROM connect_host_identity WHERE id = 'self'`).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out domain.ConnectHostIdentity
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SaveConnectHostIdentity persists the desktop Ed25519 identity atomically.
func (s *Store) SaveConnectHostIdentity(ctx context.Context, ident domain.ConnectHostIdentity) error {
	if ident.CreatedAt.IsZero() {
		ident.CreatedAt = time.Now().UTC()
	}
	raw, err := json.Marshal(ident)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO connect_host_identity (id, host_id, payload_json, updated_at)
		VALUES ('self', ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			host_id = excluded.host_id,
			payload_json = excluded.payload_json,
			updated_at = excluded.updated_at`,
		ident.HostID, string(raw), time.Now().UTC().Format(time.RFC3339Nano))
	if err == nil {
		s.bumpMutation()
	}
	return err
}

// ListPairedMobileDevices lists all authorized mobile devices ordered by most recent activity.
func (s *Store) ListPairedMobileDevices(ctx context.Context) ([]domain.PairedMobileDevice, error) {
	var out []domain.PairedMobileDevice
	err := s.withPairedDevicesCache(ctx, func(st *pairedDeviceCacheState) {
		out = make([]domain.PairedMobileDevice, len(st.ordered))
		for i := range st.ordered {
			out[i] = clonePairedMobileDevice(st.ordered[i])
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetPairedMobileDeviceByPubKey looks up an authorized mobile device by its base64url Ed25519 public key.
func (s *Store) GetPairedMobileDeviceByPubKey(ctx context.Context, pubKeyB64 string) (*domain.PairedMobileDevice, error) {
	pubKeyB64 = strings.TrimSpace(pubKeyB64)
	if pubKeyB64 == "" {
		return nil, nil
	}
	var out *domain.PairedMobileDevice
	err := s.withPairedDevicesCache(ctx, func(st *pairedDeviceCacheState) {
		if idx, ok := st.byPubKey[pubKeyB64]; ok {
			cp := clonePairedMobileDevice(st.ordered[idx])
			out = &cp
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpsertPairedMobileDevice inserts or updates an authorized mobile device.
func (s *Store) UpsertPairedMobileDevice(ctx context.Context, dev domain.PairedMobileDevice) error {
	now := time.Now().UTC()
	if dev.PairedAt.IsZero() {
		dev.PairedAt = now
	}
	pubKey := strings.TrimSpace(dev.DevicePubKey)
	dev.DevicePubKey = pubKey
	raw, err := json.Marshal(dev)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer s.rollbackTx(tx)
	if _, err = tx.ExecContext(ctx, `DELETE FROM connect_paired_devices WHERE id = ? OR device_pub_key = ?`, dev.ID, pubKey); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
		INSERT INTO connect_paired_devices (id, device_pub_key, fingerprint, payload_json, updated_at)
		VALUES (?, ?, ?, ?, ?)`,
		dev.ID, pubKey, dev.Fingerprint, string(raw), now.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return s.commitTxWith(tx, s.invalidatePairedDevicesCache)
}

// DeletePairedMobileDevice revokes a paired mobile device by ID or public key.
func (s *Store) DeletePairedMobileDevice(ctx context.Context, idOrPubKey string) (bool, error) {
	idOrPubKey = strings.TrimSpace(idOrPubKey)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer s.rollbackTx(tx)
	res, err := tx.ExecContext(ctx, `DELETE FROM connect_paired_devices WHERE id = ? OR device_pub_key = ?`, idOrPubKey, idOrPubKey)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if err := s.commitTxWith(tx, s.invalidatePairedDevicesCache); err != nil {
		return false, err
	}
	return true, nil
}

// ListPairedPeersByRole lists authorized Connect peers filtered by role ("mobile" | "desktop_peer").
// Legacy devices without an explicit Role are treated as "mobile". Empty role returns all peers.
func (s *Store) ListPairedPeersByRole(ctx context.Context, role string) ([]domain.PairedMobileDevice, error) {
	all, err := s.ListPairedMobileDevices(ctx)
	if err != nil {
		return nil, err
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		return all, nil
	}
	out := make([]domain.PairedMobileDevice, 0, len(all))
	for _, dev := range all {
		devRole := strings.ToLower(strings.TrimSpace(dev.Role))
		if devRole == "" {
			devRole = "mobile"
		}
		if devRole == role {
			out = append(out, dev)
		}
	}
	return out, nil
}

// UpsertPairedPeer inserts or updates an authorized Connect peer (mobile device or same-space desktop peer).
func (s *Store) UpsertPairedPeer(ctx context.Context, peer domain.PairedMobileDevice) error {
	return s.UpsertPairedMobileDevice(ctx, peer)
}
