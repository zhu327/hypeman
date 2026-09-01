package instances

import (
	"context"
	"fmt"
)

// SnapshotIntegrityState describes whether a snapshot was verified. Legacy
// snapshots intentionally remain readable but are reported as unverified.
type SnapshotIntegrityState string

const (
	SnapshotIntegrityVerified         SnapshotIntegrityState = "verified"
	SnapshotIntegrityLegacyUnverified SnapshotIntegrityState = "legacy_unverified"
)

// SnapshotIntegrityManager is the optional path-free integrity API implemented
// by the manager returned by NewManager. Keeping it separate preserves
// compatibility for existing Manager implementations.
type SnapshotIntegrityManager interface {
	ScrubSnapshot(context.Context, string) (*SnapshotScrubResult, error)
}

// SnapshotScrubResult is path-free integrity information for one snapshot.
type SnapshotScrubResult struct {
	SnapshotID     string
	State          SnapshotIntegrityState
	ArtifactSHA256 string
}

// ScrubSnapshot verifies the same immutable artifact checksum used by restore
// and fork. It serializes with memory preparation/compression for this snapshot.
func (m *manager) ScrubSnapshot(ctx context.Context, snapshotID string) (*SnapshotScrubResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rec, err := m.loadSnapshotRecord(snapshotID)
	if err != nil {
		return nil, err
	}
	result := &SnapshotScrubResult{SnapshotID: snapshotID, ArtifactSHA256: rec.Snapshot.ArtifactSHA256}
	if rec.Snapshot.ArtifactSHA256 == "" {
		result.State = SnapshotIntegrityLegacyUnverified
		return result, nil
	}
	err = m.withSnapshotMemoryPrepareLock(m.paths.SnapshotGuestDir(snapshotID), func() error {
		return m.verifySnapshotArtifact(rec)
	})
	if err != nil {
		return nil, fmt.Errorf("scrub snapshot: %w", err)
	}
	result.State = SnapshotIntegrityVerified
	return result, nil
}
