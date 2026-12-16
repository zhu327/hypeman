package instances

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/kernel/hypeman/lib/hypervisor"
	"github.com/stretchr/testify/require"
)

func TestSnapshotArtifactSHA256DetectsMutation(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "disk"), []byte("before"), 0600))
	before, err := snapshotArtifactSHA256(dir)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "disk"), []byte("after"), 0600))
	after, err := snapshotArtifactSHA256(dir)
	require.NoError(t, err)
	require.NotEqual(t, before, after)
}

func TestCorruptSnapshotRestoreAndForkDoNotChangeTargets(t *testing.T) {
	mgr, _ := setupTestManager(t)
	ctx := context.Background()
	hvType := mgr.defaultHypervisor
	sourceID := "corrupt-snapshot-source"
	createStandbySnapshotSourceFixture(t, mgr, sourceID, sourceID, hvType)

	snapshotID := "corrupt-snapshot"
	guestDir := mgr.paths.SnapshotGuestDir(snapshotID)
	require.NoError(t, os.MkdirAll(guestDir, 0o755))
	require.NoError(t, mgr.copySnapshotPayload(sourceID, guestDir))
	sourceMeta, err := mgr.loadMetadata(sourceID)
	require.NoError(t, err)
	rec := &snapshotRecord{Snapshot: Snapshot{Id: snapshotID, Name: snapshotID, Kind: SnapshotKindStandby,
		SourceInstanceID: sourceID, SourceName: sourceMeta.Name, SourceHypervisor: hvType, CreatedAt: time.Now()},
		StoredMetadata: sourceMeta.StoredMetadata}
	require.NoError(t, mgr.finalizeSnapshotArtifact(rec, guestDir))
	require.NoError(t, mgr.saveSnapshotRecord(rec))

	corruptPath := filepath.Join(guestDir, "snapshots", "snapshot-latest", "state")
	require.NoError(t, os.WriteFile(corruptPath, []byte("corrupt"), 0o644))
	before, err := os.ReadFile(filepath.Join(mgr.paths.InstanceSnapshotLatest(sourceID), "state"))
	require.NoError(t, err)

	_, err = mgr.RestoreSnapshot(ctx, sourceID, snapshotID, RestoreSnapshotRequest{TargetState: StateStandby})
	require.ErrorContains(t, err, "checksum mismatch")
	after, err := os.ReadFile(filepath.Join(mgr.paths.InstanceSnapshotLatest(sourceID), "state"))
	require.NoError(t, err)
	require.Equal(t, before, after, "corrupt restore must not replace the target payload")

	forkID := "corrupt-snapshot-fork"
	_, err = mgr.ForkSnapshot(ctx, snapshotID, ForkSnapshotRequest{ID: forkID, Name: forkID, TargetState: StateStandby})
	require.ErrorContains(t, err, "checksum mismatch")
	require.NoDirExists(t, mgr.paths.InstanceDir(forkID), "corrupt fork must not create a target")
}

func TestReplaceInstanceWithSnapshotPayloadPreservesExistingOnStagingFailure(t *testing.T) {
	mgr, _ := setupTestManager(t)
	instanceID := "atomic-restore-target"
	snapshotID := "atomic-restore-source"
	instanceDir := mgr.paths.InstanceDir(instanceID)
	snapshotDir := mgr.paths.SnapshotGuestDir(snapshotID)
	require.NoError(t, os.MkdirAll(instanceDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(instanceDir, "marker"), []byte("existing"), 0o600))
	require.NoError(t, os.MkdirAll(snapshotDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(snapshotDir, "replacement"), []byte("new"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(snapshotDir, "unsupported"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(snapshotDir, "unsupported", "ok"), []byte("ok"), 0o600))
	fifo := filepath.Join(snapshotDir, "unsupported-entry")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))

	err := mgr.replaceInstanceWithSnapshotPayload(snapshotID, instanceID)
	require.ErrorContains(t, err, "unsupported file type")
	got, readErr := os.ReadFile(filepath.Join(instanceDir, "marker"))
	require.NoError(t, readErr)
	require.Equal(t, "existing", string(got))
	require.NoFileExists(t, filepath.Join(instanceDir, "replacement"))
}

func TestSnapshotCompatibilityKeyIncludesRuntimeInputs(t *testing.T) {
	base := StoredMetadata{HypervisorType: hypervisor.TypeFirecracker, HypervisorVersion: "1.10", KernelVersion: "6.1", Platform: "linux/amd64"}
	key := SnapshotCompatibilityKey(base)
	for _, mutate := range []func(*StoredMetadata){
		func(m *StoredMetadata) { m.HypervisorType = hypervisor.TypeQEMU },
		func(m *StoredMetadata) { m.HypervisorVersion = "1.11" },
		func(m *StoredMetadata) { m.KernelVersion = "6.2" },
		func(m *StoredMetadata) { m.Platform = "linux/arm64" },
	} {
		other := base
		mutate(&other)
		require.NotEqual(t, key, SnapshotCompatibilityKey(other))
	}
}

func TestRefreshSnapshotArtifactDigestAfterInPlaceRewrite(t *testing.T) {
	mgr, _ := setupTestManager(t)
	snapshotID := "digest-refresh"
	guestDir := mgr.paths.SnapshotGuestDir(snapshotID)
	require.NoError(t, os.MkdirAll(guestDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(guestDir, "mem.zst"), []byte("compressed"), 0o600))

	rec := &snapshotRecord{Snapshot: Snapshot{Id: snapshotID, Name: snapshotID, Kind: SnapshotKindStandby, CreatedAt: time.Now()}}
	require.NoError(t, mgr.finalizeSnapshotArtifact(rec, guestDir))
	require.NoError(t, mgr.saveSnapshotRecord(rec))

	// Simulate ensureSnapshotMemoryReady replacing the compressed file in place.
	require.NoError(t, os.Remove(filepath.Join(guestDir, "mem.zst")))
	require.NoError(t, os.WriteFile(filepath.Join(guestDir, "mem"), []byte("raw-data"), 0o600))
	require.NoError(t, mgr.refreshSnapshotArtifactDigest(snapshotID))

	updated, err := mgr.loadSnapshotRecord(snapshotID)
	require.NoError(t, err)
	want, err := snapshotArtifactSHA256(guestDir)
	require.NoError(t, err)
	require.Equal(t, want, updated.Snapshot.ArtifactSHA256)
	require.NotEqual(t, rec.Snapshot.ArtifactSHA256, updated.Snapshot.ArtifactSHA256)
	require.NoError(t, mgr.verifySnapshotArtifact(updated))
}
