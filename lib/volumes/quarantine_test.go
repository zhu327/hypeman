package volumes

import (
	"context"
	"testing"
	"time"

	"github.com/kernel/hypeman/lib/paths"
	"github.com/stretchr/testify/require"
)

func quarantineVolumeFixture(t *testing.T, attached bool) (*manager, string) {
	t.Helper()
	p := paths.New(t.TempDir())
	m := NewManager(p, 0, nil).(*manager)
	id := "dataset"
	require.NoError(t, ensureVolumeDir(p, id))
	atts := []storedAttachment(nil)
	if attached {
		atts = []storedAttachment{{InstanceID: "active", Readonly: true}}
	}
	require.NoError(t, saveMetadata(p, &storedMetadata{Id: id, Name: id, SizeGb: 1, CreatedAt: time.Now().Format(time.RFC3339), Attachments: atts}))
	return m, id
}

func TestVolumeQuarantineLifecycleAndActiveRejection(t *testing.T) {
	ctx := context.Background()
	m, id := quarantineVolumeFixture(t, false)
	claim, err := m.QuarantineVolume(ctx, id, "claim")
	require.NoError(t, err)
	retry, err := m.QuarantineVolume(ctx, id, "claim")
	require.NoError(t, err)
	require.Equal(t, claim.Token, retry.Token)
	require.NoError(t, m.RollbackVolumeQuarantine(ctx, claim.ClaimID, claim.Token))
	require.NoError(t, m.RollbackVolumeQuarantine(ctx, claim.ClaimID, claim.Token))
	_, err = m.GetVolume(ctx, id)
	require.NoError(t, err)

	m, id = quarantineVolumeFixture(t, true)
	_, err = m.QuarantineVolume(ctx, id, "active")
	require.ErrorIs(t, err, ErrInUse)
}

func TestVolumeQuarantineFinalizeRetry(t *testing.T) {
	m, id := quarantineVolumeFixture(t, false)
	c, err := m.QuarantineVolume(context.Background(), id, "final")
	require.NoError(t, err)
	require.NoError(t, m.FinalizeVolumeQuarantine(context.Background(), c.ClaimID, c.Token))
	require.NoError(t, m.FinalizeVolumeQuarantine(context.Background(), c.ClaimID, c.Token))
}
