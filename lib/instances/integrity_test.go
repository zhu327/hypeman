package instances

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScrubSnapshotDistinguishesLegacyAndDetectsCorruption(t *testing.T) {
	m, _ := setupTestManager(t)
	legacyID := "legacy-scrub"
	require.NoError(t, os.MkdirAll(m.paths.SnapshotGuestDir(legacyID), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(m.paths.SnapshotGuestDir(legacyID), "disk"), []byte("legacy"), 0600))
	require.NoError(t, m.saveSnapshotRecord(&snapshotRecord{Snapshot: Snapshot{Id: legacyID}}))
	result, err := m.ScrubSnapshot(context.Background(), legacyID)
	require.NoError(t, err)
	require.Equal(t, SnapshotIntegrityLegacyUnverified, result.State)

	verifiedID := "verified-scrub"
	guestDir := m.paths.SnapshotGuestDir(verifiedID)
	require.NoError(t, os.MkdirAll(guestDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(guestDir, "disk"), []byte("before"), 0600))
	rec := &snapshotRecord{Snapshot: Snapshot{Id: verifiedID}}
	require.NoError(t, m.finalizeSnapshotArtifact(rec, guestDir))
	require.NoError(t, m.saveSnapshotRecord(rec))
	result, err = m.ScrubSnapshot(context.Background(), verifiedID)
	require.NoError(t, err)
	require.Equal(t, SnapshotIntegrityVerified, result.State)
	require.NoError(t, os.WriteFile(filepath.Join(guestDir, "disk"), []byte("after"), 0600))
	_, err = m.ScrubSnapshot(context.Background(), verifiedID)
	require.ErrorContains(t, err, "checksum mismatch")
}
