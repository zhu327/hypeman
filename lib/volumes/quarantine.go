package volumes

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const (
	VolumeQuarantineActive     = "active"
	VolumeQuarantineRolledBack = "rolled_back"
	VolumeQuarantineFinalized  = "finalized"
)

var (
	ErrQuarantineConflict     = errors.New("volume quarantine claim conflict")
	ErrInvalidQuarantineToken = errors.New("invalid volume quarantine token")
)

// QuarantineClaim is path-free durable quarantine state.
type QuarantineClaim struct {
	ClaimID, Token, VolumeID, State string
	CreatedAt                       time.Time
}

// QuarantineManager is an optional interface implemented by NewManager's
// result, separate from Manager for compatibility with existing implementations.
type QuarantineManager interface {
	QuarantineVolume(context.Context, string, string) (*QuarantineClaim, error)
	RollbackVolumeQuarantine(context.Context, string, string) error
	FinalizeVolumeQuarantine(context.Context, string, string) error
	ListVolumeQuarantines(context.Context) ([]QuarantineClaim, error)
}

type volumeQuarantineManifest struct {
	ClaimID   string    `json:"claim_id"`
	Token     string    `json:"token"`
	VolumeID  string    `json:"volume_id"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
}

func (m *manager) QuarantineVolume(_ context.Context, id, claimID string) (*QuarantineClaim, error) {
	if err := validateVolumeID(id); err != nil {
		return nil, err
	}
	if err := validateVolumeID(claimID); err != nil {
		return nil, err
	}
	lock := m.getVolumeLock(id)
	lock.Lock()
	defer lock.Unlock()
	if existing, err := m.readVolumeQuarantine(claimID); err == nil {
		if existing.VolumeID != id {
			return nil, ErrQuarantineConflict
		}
		if err := m.reconcileVolumeQuarantine(existing); err != nil {
			return nil, err
		}
		return volumeClaim(existing), nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	meta, err := loadMetadata(m.paths, id)
	if err != nil {
		return nil, err
	}
	if len(meta.Attachments) != 0 {
		return nil, ErrInUse
	}
	token, err := volumeToken()
	if err != nil {
		return nil, err
	}
	manifest := &volumeQuarantineManifest{ClaimID: claimID, Token: token, VolumeID: id, State: VolumeQuarantineActive, CreatedAt: time.Now().UTC()}
	if err := m.writeVolumeQuarantine(manifest); err != nil {
		return nil, err
	}
	if err := os.Rename(m.paths.VolumeDir(id), m.volumeQuarantinePayload(claimID)); err != nil {
		return nil, fmt.Errorf("quarantine volume: %w", err)
	}
	if err := volumeSyncDir(m.paths.VolumesDir()); err != nil {
		return nil, err
	}
	m.subtractVolumeBytes(int64(meta.SizeGb) * 1024 * 1024 * 1024)
	return volumeClaim(manifest), nil
}

func (m *manager) RollbackVolumeQuarantine(_ context.Context, claimID, token string) error {
	manifest, err := m.readVolumeQuarantine(claimID)
	if err != nil {
		return err
	}
	lock := m.getVolumeLock(manifest.VolumeID)
	lock.Lock()
	defer lock.Unlock()
	if manifest.Token != token {
		return ErrInvalidQuarantineToken
	}
	if manifest.State == VolumeQuarantineRolledBack {
		return nil
	}
	if manifest.State != VolumeQuarantineActive {
		return ErrQuarantineConflict
	}
	if _, err := os.Stat(m.paths.VolumeDir(manifest.VolumeID)); err == nil {
		return ErrQuarantineConflict
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(m.volumeQuarantinePayload(claimID), m.paths.VolumeDir(manifest.VolumeID)); err != nil {
		return err
	}
	if err := volumeSyncDir(m.paths.VolumesDir()); err != nil {
		return err
	}
	manifest.State = VolumeQuarantineRolledBack
	if err := m.writeVolumeQuarantine(manifest); err != nil {
		return err
	}
	if meta, err := loadMetadata(m.paths, manifest.VolumeID); err == nil {
		m.addVolumeBytes(int64(meta.SizeGb) * 1024 * 1024 * 1024)
	}
	return nil
}

func (m *manager) FinalizeVolumeQuarantine(_ context.Context, claimID, token string) error {
	manifest, err := m.readVolumeQuarantine(claimID)
	if err != nil {
		return err
	}
	lock := m.getVolumeLock(manifest.VolumeID)
	lock.Lock()
	defer lock.Unlock()
	if manifest.Token != token {
		return ErrInvalidQuarantineToken
	}
	if manifest.State == VolumeQuarantineFinalized {
		return nil
	}
	if manifest.State != VolumeQuarantineActive {
		return ErrQuarantineConflict
	}
	if err := os.RemoveAll(m.volumeQuarantinePayload(claimID)); err != nil {
		return err
	}
	manifest.State = VolumeQuarantineFinalized
	return m.writeVolumeQuarantine(manifest)
}

func (m *manager) ListVolumeQuarantines(_ context.Context) ([]QuarantineClaim, error) {
	entries, err := os.ReadDir(m.volumeQuarantineDir())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := []QuarantineClaim{}
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		v, err := m.readVolumeQuarantine(e.Name()[:len(e.Name())-5])
		if err != nil {
			return nil, err
		}
		lock := m.getVolumeLock(v.VolumeID)
		lock.Lock()
		err = m.reconcileVolumeQuarantine(v)
		lock.Unlock()
		if err != nil {
			return nil, err
		}
		out = append(out, *volumeClaim(v))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClaimID < out[j].ClaimID })
	return out, nil
}
func (m *manager) volumeQuarantineDir() string {
	return filepath.Join(m.paths.VolumesDir(), ".quarantine")
}
func (m *manager) volumeQuarantinePayload(id string) string {
	return filepath.Join(m.volumeQuarantineDir(), id+".payload")
}
func (m *manager) volumeQuarantineManifest(id string) string {
	return filepath.Join(m.volumeQuarantineDir(), id+".json")
}
func (m *manager) readVolumeQuarantine(id string) (*volumeQuarantineManifest, error) {
	if err := validateVolumeID(id); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(m.volumeQuarantineManifest(id))
	if err != nil {
		return nil, err
	}
	var v volumeQuarantineManifest
	err = json.Unmarshal(b, &v)
	return &v, err
}
func (m *manager) writeVolumeQuarantine(v *volumeQuarantineManifest) error {
	d := m.volumeQuarantineDir()
	if err := os.MkdirAll(d, 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(d, ".manifest-*")
	if err != nil {
		return err
	}
	n := f.Name()
	defer os.Remove(n)
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(n, m.volumeQuarantineManifest(v.ClaimID)); err != nil {
		return err
	}
	return volumeSyncDir(d)
}
func (m *manager) reconcileVolumeQuarantine(v *volumeQuarantineManifest) error {
	if v.State != VolumeQuarantineActive {
		return nil
	}
	_, sourceErr := os.Stat(m.paths.VolumeDir(v.VolumeID))
	_, payloadErr := os.Stat(m.volumeQuarantinePayload(v.ClaimID))
	sourceExists, payloadExists := sourceErr == nil, payloadErr == nil
	if sourceErr != nil && !os.IsNotExist(sourceErr) {
		return sourceErr
	}
	if payloadErr != nil && !os.IsNotExist(payloadErr) {
		return payloadErr
	}
	switch {
	case sourceExists && !payloadExists:
		v.State = VolumeQuarantineRolledBack
		return m.writeVolumeQuarantine(v)
	case !sourceExists && !payloadExists:
		v.State = VolumeQuarantineFinalized
		return m.writeVolumeQuarantine(v)
	case sourceExists && payloadExists:
		return ErrQuarantineConflict
	default:
		return nil
	}
}

func volumeClaim(v *volumeQuarantineManifest) *QuarantineClaim {
	return &QuarantineClaim{ClaimID: v.ClaimID, Token: v.Token, VolumeID: v.VolumeID, State: v.State, CreatedAt: v.CreatedAt}
}
func volumeToken() (string, error) {
	var b [32]byte
	_, err := rand.Read(b[:])
	return hex.EncodeToString(b[:]), err
}
func volumeSyncDir(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
