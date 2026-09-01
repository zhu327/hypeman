package images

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

	"github.com/kernel/hypeman/lib/paths"
)

// ReferenceGuard is called while the image manager's mutation lock is held.
// It must return ErrInUse (or another error) when the digest-pinned image may
// not be quarantined. The callback must not call back into this image manager.
type ReferenceGuard func(context.Context, ImageIdentity) error

// ImageIdentity identifies an image without exposing its storage path.
type ImageIdentity struct {
	Repository string
	Digest     string
}

// QuarantineClaim is the durable, path-free state of an image quarantine.
type QuarantineClaim struct {
	ClaimID   string
	Token     string
	Image     ImageIdentity
	State     string
	CreatedAt time.Time
}

const (
	QuarantineActive     = "active"
	QuarantineRolledBack = "rolled_back"
	QuarantineFinalized  = "finalized"
)

var (
	ErrInUse         = errors.New("image is referenced or in use")
	ErrClaimConflict = errors.New("quarantine claim conflicts with existing claim")
	ErrInvalidToken  = errors.New("invalid quarantine token")
)

// QuarantineManager is the optional integrity lifecycle implemented by the
// manager returned by NewManager. It is separate from Manager so existing
// Manager implementations remain source compatible.
type QuarantineManager interface {
	QuarantineImage(context.Context, string, string, ReferenceGuard) (*QuarantineClaim, error)
	RollbackImageQuarantine(context.Context, string, string) error
	FinalizeImageQuarantine(context.Context, string, string, ReferenceGuard) error
	ListImageQuarantines(context.Context) ([]QuarantineClaim, error)
}

type imageQuarantineManifest struct {
	ClaimID   string        `json:"claim_id"`
	Token     string        `json:"token"`
	Image     ImageIdentity `json:"image"`
	State     string        `json:"state"`
	CreatedAt time.Time     `json:"created_at"`
}

func (m *manager) QuarantineImage(ctx context.Context, name, claimID string, guard ReferenceGuard) (*QuarantineClaim, error) {
	if err := paths.ValidatePathComponent(claimID); err != nil {
		return nil, fmt.Errorf("invalid claim id: %w", err)
	}
	m.createMu.Lock()
	defer m.createMu.Unlock()

	ref, err := ParseNormalizedRef(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidName, err)
	}
	digestHex := ref.DigestHex()
	if !ref.IsDigest() {
		digestHex, err = resolveTag(m.paths, ref.Repository(), ref.Tag())
		if err != nil {
			return nil, err
		}
	}
	identity := ImageIdentity{Repository: ref.Repository(), Digest: "sha256:" + digestHex}
	if existing, err := m.readImageQuarantine(claimID); err == nil {
		if existing.Image != identity {
			return nil, ErrClaimConflict
		}
		if err := m.reconcileImageQuarantine(existing); err != nil {
			return nil, err
		}
		return imageClaim(existing), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if _, err := readMetadata(m.paths, identity.Repository, digestHex); err != nil {
		return nil, err
	}
	if guard == nil {
		return nil, errors.New("image quarantine requires a reference guard")
	}
	if err := guard(ctx, identity); err != nil {
		return nil, err
	}

	token, err := randomToken()
	if err != nil {
		return nil, err
	}
	manifest := &imageQuarantineManifest{ClaimID: claimID, Token: token, Image: identity, State: QuarantineActive, CreatedAt: time.Now().UTC()}
	if err := m.writeImageQuarantine(manifest); err != nil {
		return nil, err
	}
	source := digestDir(m.paths, identity.Repository, digestHex)
	payload := m.imageQuarantinePayload(claimID)
	if err := os.Rename(source, payload); err != nil {
		return nil, fmt.Errorf("quarantine image: %w", err)
	}
	if err := syncDir(filepath.Dir(source)); err != nil {
		return nil, fmt.Errorf("sync image repository: %w", err)
	}
	if err := syncDir(m.imageQuarantineDir()); err != nil {
		return nil, fmt.Errorf("sync image quarantine: %w", err)
	}
	m.refreshDiskUsageTotals()
	return imageClaim(manifest), nil
}

func (m *manager) RollbackImageQuarantine(_ context.Context, claimID, token string) error {
	m.createMu.Lock()
	defer m.createMu.Unlock()
	manifest, err := m.readImageQuarantine(claimID)
	if err != nil {
		return err
	}
	if manifest.Token != token {
		return ErrInvalidToken
	}
	if manifest.State == QuarantineRolledBack {
		return nil
	}
	if manifest.State != QuarantineActive {
		return ErrClaimConflict
	}
	digestHex := manifest.Image.Digest[len("sha256:"):]
	target := digestDir(m.paths, manifest.Image.Repository, digestHex)
	if _, err := os.Stat(target); err == nil {
		return ErrClaimConflict
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
		return err
	}
	if err := os.Rename(m.imageQuarantinePayload(claimID), target); err != nil {
		return fmt.Errorf("restore image: %w", err)
	}
	if err := syncDir(filepath.Dir(target)); err != nil {
		return err
	}
	manifest.State = QuarantineRolledBack
	if err := m.writeImageQuarantine(manifest); err != nil {
		return err
	}
	m.refreshDiskUsageTotals()
	return nil
}

func (m *manager) FinalizeImageQuarantine(ctx context.Context, claimID, token string, guard ReferenceGuard) error {
	m.createMu.Lock()
	defer m.createMu.Unlock()
	manifest, err := m.readImageQuarantine(claimID)
	if err != nil {
		return err
	}
	if manifest.Token != token {
		return ErrInvalidToken
	}
	if manifest.State == QuarantineFinalized {
		return nil
	}
	if manifest.State != QuarantineActive {
		return ErrClaimConflict
	}
	if guard == nil {
		return errors.New("image finalize requires a reference guard")
	}
	// This is deliberately the last check before destructive removal and runs
	// under createMu, the same mutation lock used by image creation/import.
	if err := guard(ctx, manifest.Image); err != nil {
		return err
	}
	digestHex := manifest.Image.Digest[len("sha256:"):]
	if err := deleteTagsForDigest(m.paths, manifest.Image.Repository, digestHex); err != nil {
		return err
	}
	if err := os.RemoveAll(m.imageQuarantinePayload(claimID)); err != nil {
		return err
	}
	if err := syncDir(m.imageQuarantineDir()); err != nil {
		return err
	}
	manifest.State = QuarantineFinalized
	return m.writeImageQuarantine(manifest)
}

func (m *manager) ListImageQuarantines(_ context.Context) ([]QuarantineClaim, error) {
	m.createMu.Lock()
	defer m.createMu.Unlock()
	entries, err := os.ReadDir(m.imageQuarantineDir())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]QuarantineClaim, 0)
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		claimID := entry.Name()[:len(entry.Name())-len(".json")]
		manifest, err := m.readImageQuarantine(claimID)
		if err != nil {
			return nil, err
		}
		if err := m.reconcileImageQuarantine(manifest); err != nil {
			return nil, err
		}
		out = append(out, *imageClaim(manifest))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClaimID < out[j].ClaimID })
	return out, nil
}

func (m *manager) imageQuarantineDir() string {
	return filepath.Join(m.paths.ImagesDir(), ".quarantine")
}
func (m *manager) imageQuarantinePayload(id string) string {
	return filepath.Join(m.imageQuarantineDir(), id+".payload")
}
func (m *manager) imageQuarantineManifest(id string) string {
	return filepath.Join(m.imageQuarantineDir(), id+".json")
}
func (m *manager) readImageQuarantine(id string) (*imageQuarantineManifest, error) {
	if err := paths.ValidatePathComponent(id); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(m.imageQuarantineManifest(id))
	if err != nil {
		return nil, err
	}
	var manifest imageQuarantineManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}
func (m *manager) writeImageQuarantine(manifest *imageQuarantineManifest) error {
	return writeDurableJSON(m.imageQuarantineDir(), m.imageQuarantineManifest(manifest.ClaimID), manifest)
}

func (m *manager) reconcileImageQuarantine(manifest *imageQuarantineManifest) error {
	if manifest.State != QuarantineActive {
		return nil
	}
	digestHex := manifest.Image.Digest[len("sha256:"):]
	_, sourceErr := os.Stat(digestDir(m.paths, manifest.Image.Repository, digestHex))
	_, payloadErr := os.Stat(m.imageQuarantinePayload(manifest.ClaimID))
	sourceExists, payloadExists := sourceErr == nil, payloadErr == nil
	if sourceErr != nil && !os.IsNotExist(sourceErr) {
		return sourceErr
	}
	if payloadErr != nil && !os.IsNotExist(payloadErr) {
		return payloadErr
	}
	switch {
	case sourceExists && !payloadExists:
		// The durable manifest is the rename intent. A crash after persisting it
		// but before rename resumes quarantine.
		if err := os.Rename(digestDir(m.paths, manifest.Image.Repository, digestHex), m.imageQuarantinePayload(manifest.ClaimID)); err != nil {
			return fmt.Errorf("resume quarantine image: %w", err)
		}
		if err := syncDir(filepath.Dir(digestDir(m.paths, manifest.Image.Repository, digestHex))); err != nil {
			return err
		}
		return syncDir(m.imageQuarantineDir())
	case !sourceExists && !payloadExists:
		manifest.State = QuarantineFinalized
		return m.writeImageQuarantine(manifest)
	case sourceExists && payloadExists:
		return ErrClaimConflict
	default:
		return nil
	}
}
func imageClaim(m *imageQuarantineManifest) *QuarantineClaim {
	return &QuarantineClaim{ClaimID: m.ClaimID, Token: m.Token, Image: m.Image, State: m.State, CreatedAt: m.CreatedAt}
}
func randomToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
func writeDurableJSON(dir, path string, value any) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".manifest-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	return syncDir(dir)
}
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
