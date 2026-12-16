package images

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strings"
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
	// Layout records the storage layout quarantined so rollback and finalize
	// restore/remove the same directory. Empty means a legacy claim written
	// before the shared content-addressed layout existed.
	Layout string `json:"layout,omitempty"`
	// Legacy marks a content-layout claim that also hid a stale legacy digest
	// directory, which would otherwise become visible again after the content
	// directory moved away.
	Legacy bool `json:"legacy,omitempty"`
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
	layout := resolveImageLayout(m.paths, identity.Repository, digestHex)
	if _, err := readMetadataAt(layout); err != nil {
		return nil, err
	}
	// Shared content is referenced by tag symlinks under repository names. A
	// quarantine only deletes tags in the requested repository, so refuse to
	// move content another repository still references.
	if layout.content {
		refs, err := tagsForDigestAcrossRepositories(m.paths, digestHex)
		if err != nil {
			return nil, err
		}
		for _, tagRef := range refs {
			if tagRef.repository != identity.Repository {
				return nil, fmt.Errorf("%w: digest %s is also referenced by %s:%s", ErrInUse, identity.Digest, tagRef.repository, tagRef.tag)
			}
		}
	}
	if guard == nil {
		return nil, errors.New("image quarantine requires a reference guard")
	}
	if err := guard(ctx, identity); err != nil {
		return nil, err
	}

	layoutKind := "legacy"
	if layout.content {
		layoutKind = "content"
	}
	legacyPath := m.paths.ImageDigestDir(identity.Repository, digestHex)
	hasLegacy := false
	if layout.content {
		if _, err := os.Stat(legacyPath); err == nil {
			hasLegacy = true
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	token, err := randomToken()
	if err != nil {
		return nil, err
	}
	manifest := &imageQuarantineManifest{
		ClaimID:   claimID,
		Token:     token,
		Image:     identity,
		State:     QuarantineActive,
		CreatedAt: time.Now().UTC(),
		Layout:    layoutKind,
		Legacy:    hasLegacy,
	}
	if err := m.writeImageQuarantine(manifest); err != nil {
		return nil, err
	}
	source := layout.dir
	payload := m.imageQuarantinePayload(claimID)
	if err := os.Rename(source, payload); err != nil {
		return nil, fmt.Errorf("quarantine image: %w", err)
	}
	if err := syncDir(filepath.Dir(source)); err != nil {
		return nil, fmt.Errorf("sync image repository: %w", err)
	}
	if hasLegacy {
		if err := os.Rename(legacyPath, m.imageQuarantineLegacyPayload(claimID)); err != nil {
			return nil, fmt.Errorf("quarantine legacy image: %w", err)
		}
		if err := syncDir(filepath.Dir(legacyPath)); err != nil {
			return nil, fmt.Errorf("sync legacy image repository: %w", err)
		}
	}
	if err := syncDir(m.imageQuarantineDir()); err != nil {
		return nil, fmt.Errorf("sync image quarantine: %w", err)
	}
	m.layers.refreshDiskUsageTotals()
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
	if err := m.reconcileImageQuarantine(manifest); err != nil {
		return err
	}
	if manifest.State == QuarantineFinalized {
		return ErrClaimConflict
	}
	target := m.imageQuarantineTarget(manifest)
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
	if manifest.Layout == "content" && manifest.Legacy {
		legacyPath := m.paths.ImageDigestDir(manifest.Image.Repository, manifest.Image.Digest[len("sha256:"):])
		legacyPayload := m.imageQuarantineLegacyPayload(claimID)
		if _, err := os.Stat(legacyPath); err == nil {
			return ErrClaimConflict
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := os.Rename(legacyPayload, legacyPath); err != nil {
			return fmt.Errorf("restore legacy image: %w", err)
		}
		if err := syncDir(filepath.Dir(legacyPath)); err != nil {
			return err
		}
	}
	manifest.State = QuarantineRolledBack
	if err := m.writeImageQuarantine(manifest); err != nil {
		return err
	}
	m.layers.refreshDiskUsageTotals()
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
	if err := m.reconcileImageQuarantine(manifest); err != nil {
		return err
	}
	if manifest.State == QuarantineFinalized {
		return nil
	}
	if len(manifest.Image.Digest) <= len("sha256:") {
		return fmt.Errorf("%w: invalid image digest %q", ErrInvalidName, manifest.Image.Digest)
	}
	digestHex := strings.TrimPrefix(manifest.Image.Digest, "sha256:")
	if guard == nil {
		return errors.New("image finalize requires a reference guard")
	}
	// This is deliberately the last check before destructive removal and runs
	// under createMu, the same mutation lock used by image creation/import.
	if err := guard(ctx, manifest.Image); err != nil {
		return err
	}
	if _, err := os.Stat(m.imageQuarantineTarget(manifest)); err == nil {
		return ErrClaimConflict
	} else if !os.IsNotExist(err) {
		return err
	}
	payload := m.imageQuarantinePayload(claimID)
	tags, err := tagsForDigest(m.paths, manifest.Image.Repository, digestHex)
	if err != nil {
		return err
	}
	if err := deleteTags(m.paths, manifest.Image.Repository, tags); err != nil {
		return err
	}
	tagsToClean := append([]string(nil), tags...)
	if meta, err := readMetadataFromPayload(payload); err == nil {
		if meta.RequestedTag != "" {
			tagsToClean = append(tagsToClean, meta.RequestedTag)
		}
		for _, claim := range meta.TagClaims {
			if claim.Repository == manifest.Image.Repository && claim.Tag != "" {
				tagsToClean = append(tagsToClean, claim.Tag)
			}
		}
	}
	for _, tag := range tagsToClean {
		m.forgetTagState(manifest.Image.Repository, tag)
	}
	if err := m.cancelPendingTags(manifest.Image.Repository, tagsToClean); err != nil {
		return fmt.Errorf("cancel pending image tags: %w", err)
	}
	if err := os.RemoveAll(payload); err != nil {
		return err
	}
	if err := os.RemoveAll(m.imageQuarantineLegacyPayload(claimID)); err != nil {
		return err
	}
	if manifest.Layout == "content" {
		if err := os.RemoveAll(m.paths.ImageDigestDir(manifest.Image.Repository, digestHex)); err != nil {
			return err
		}
	}
	if err := syncDir(m.imageQuarantineDir()); err != nil {
		return err
	}
	m.clearRequestedDigest(digestHex)
	manifest.State = QuarantineFinalized
	if err := m.writeImageQuarantine(manifest); err != nil {
		return err
	}
	m.layers.refreshDiskUsageTotals()
	return nil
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
func (m *manager) imageQuarantineLegacyPayload(id string) string {
	return filepath.Join(m.imageQuarantineDir(), id+".legacy")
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
	if manifest.Layout == "content" && manifest.Legacy {
		legacyHex := strings.TrimPrefix(manifest.Image.Digest, "sha256:")
		legacyPath := m.paths.ImageDigestDir(manifest.Image.Repository, legacyHex)
		legacyPayload := m.imageQuarantineLegacyPayload(manifest.ClaimID)
		_, legacyErr := os.Stat(legacyPath)
		_, legacyPayloadErr := os.Stat(legacyPayload)
		legacyExists, legacyPayloadExists := legacyErr == nil, legacyPayloadErr == nil
		if legacyErr != nil && !os.IsNotExist(legacyErr) {
			return legacyErr
		}
		if legacyPayloadErr != nil && !os.IsNotExist(legacyPayloadErr) {
			return legacyPayloadErr
		}
		switch {
		case legacyExists && !legacyPayloadExists:
			if err := os.Rename(legacyPath, legacyPayload); err != nil {
				return fmt.Errorf("resume legacy image quarantine: %w", err)
			}
			if err := syncDir(filepath.Dir(legacyPath)); err != nil {
				return err
			}
			if err := syncDir(m.imageQuarantineDir()); err != nil {
				return err
			}
		case legacyExists && legacyPayloadExists:
			return ErrClaimConflict
		}
	}
	source := m.imageQuarantineTarget(manifest)
	_, sourceErr := os.Stat(source)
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
		if err := os.Rename(source, m.imageQuarantinePayload(manifest.ClaimID)); err != nil {
			return fmt.Errorf("resume quarantine image: %w", err)
		}
		if err := syncDir(filepath.Dir(source)); err != nil {
			return err
		}
		return syncDir(m.imageQuarantineDir())
	case !sourceExists && !payloadExists:
		if manifest.Layout == "content" && manifest.Legacy {
			if _, err := os.Stat(m.imageQuarantineLegacyPayload(manifest.ClaimID)); err == nil {
				return nil
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		manifest.State = QuarantineFinalized
		return m.writeImageQuarantine(manifest)
	case sourceExists && payloadExists:
		return ErrClaimConflict
	default:
		return nil
	}
}

// imageQuarantineTarget resolves the directory a claim moved. Manifests written
// before the shared content layout existed have no Layout; prefer whichever
// candidate currently exists, and default to the legacy path they used.
func (m *manager) imageQuarantineTarget(manifest *imageQuarantineManifest) string {
	digestHex := strings.TrimPrefix(manifest.Image.Digest, "sha256:")
	content := m.paths.ImageContentDir(digestHex)
	legacy := m.paths.ImageDigestDir(manifest.Image.Repository, digestHex)
	switch manifest.Layout {
	case "content":
		return content
	case "legacy":
		return legacy
	}
	if _, err := os.Stat(legacy); err == nil {
		return legacy
	}
	if _, err := os.Stat(content); err == nil {
		return content
	}
	return legacy
}

type imageTagRef struct {
	repository string
	tag        string
}

// tagsForDigestAcrossRepositories lists every tag symlink resolving to digest
// in both the new repository-tag layout and the legacy layout.
func tagsForDigestAcrossRepositories(p *paths.Paths, digestHex string) ([]imageTagRef, error) {
	var out []imageTagRef
	seen := make(map[string]struct{})
	add := func(repository, tag string) {
		if repository == "" || repository == "." || tag == "" {
			return
		}
		key := repository + ":" + tag
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		if resolved, err := resolveTag(p, repository, tag); err == nil && resolved == digestHex {
			out = append(out, imageTagRef{repository: repository, tag: tag})
		}
	}
	newRoot := p.ImageRepositoriesDir()
	if err := filepath.WalkDir(newRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		rel, err := filepath.Rel(newRoot, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		dir := pathpkg.Dir(rel)
		if dir == "." || dir == "" {
			return nil
		}
		add(dir, pathpkg.Base(rel))
		return nil
	}); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("walk repository tags: %w", err)
	}
	imagesDir := p.ImagesDir()
	if err := filepath.WalkDir(imagesDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if path == imagesDir {
			return nil
		}
		rel, err := filepath.Rel(imagesDir, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		top := strings.SplitN(rel, "/", 2)[0]
		if entry.IsDir() {
			switch top {
			case "content", "layers", "repositories", ".quarantine":
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink == 0 {
			return nil
		}
		dir := pathpkg.Dir(rel)
		if dir == "." || dir == "" {
			return nil
		}
		add(dir, pathpkg.Base(rel))
		return nil
	}); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("walk legacy repository tags: %w", err)
	}
	return out, nil
}

func readMetadataFromPayload(payloadDir string) (*imageMetadata, error) {
	data, err := os.ReadFile(filepath.Join(payloadDir, "metadata.json"))
	if err != nil {
		return nil, err
	}
	var meta imageMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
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
