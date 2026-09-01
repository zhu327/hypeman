package images

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/kernel/hypeman/lib/paths"
	"github.com/stretchr/testify/require"
)

func newQuarantineTestManager(t *testing.T) (*manager, *paths.Paths, string) {
	t.Helper()
	p := paths.New(t.TempDir())
	m := &manager{paths: p}
	repo, digest := "docker.io/library/test", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	require.NoError(t, writeMetadata(p, repo, digest, &imageMetadata{Name: repo + "@sha256:" + digest, Digest: "sha256:" + digest, Status: StatusReady, CreatedAt: time.Now()}))
	require.NoError(t, os.WriteFile(digestPath(p, repo, digest), []byte("disk"), 0600))
	return m, p, repo + "@sha256:" + digest
}

func TestImageQuarantineRetryRollbackAndFinalize(t *testing.T) {
	ctx := context.Background()
	t.Run("rollback", func(t *testing.T) {
		m, _, name := newQuarantineTestManager(t)
		claim, err := m.QuarantineImage(ctx, name, "claim-one", func(context.Context, ImageIdentity) error { return nil })
		require.NoError(t, err)
		retry, err := m.QuarantineImage(ctx, name, "claim-one", func(context.Context, ImageIdentity) error { return errors.New("must not run") })
		require.NoError(t, err)
		require.Equal(t, claim.Token, retry.Token)
		require.NoError(t, m.RollbackImageQuarantine(ctx, claim.ClaimID, claim.Token))
		require.NoError(t, m.RollbackImageQuarantine(ctx, claim.ClaimID, claim.Token))
		_, err = m.GetImage(ctx, name)
		require.NoError(t, err)
	})
	t.Run("finalize", func(t *testing.T) {
		m, _, name := newQuarantineTestManager(t)
		claim, err := m.QuarantineImage(ctx, name, "claim-two", func(context.Context, ImageIdentity) error { return nil })
		require.NoError(t, err)
		guardCalls := 0
		guard := func(context.Context, ImageIdentity) error { guardCalls++; return nil }
		require.NoError(t, m.FinalizeImageQuarantine(ctx, claim.ClaimID, claim.Token, guard))
		require.NoError(t, m.FinalizeImageQuarantine(ctx, claim.ClaimID, claim.Token, func(context.Context, ImageIdentity) error { return errors.New("terminal replay must not guard") }))
		require.Equal(t, 1, guardCalls)
		claims, err := m.ListImageQuarantines(ctx)
		require.NoError(t, err)
		require.Equal(t, QuarantineFinalized, claims[0].State)
	})
}

func TestImageFinalizeRejectsReferenceImmediatelyBeforeRemoval(t *testing.T) {
	m, _, name := newQuarantineTestManager(t)
	claim, err := m.QuarantineImage(context.Background(), name, "finalize-guard", func(context.Context, ImageIdentity) error { return nil })
	require.NoError(t, err)
	err = m.FinalizeImageQuarantine(context.Background(), claim.ClaimID, claim.Token, func(context.Context, ImageIdentity) error { return ErrInUse })
	require.ErrorIs(t, err, ErrInUse)
	claims, err := m.ListImageQuarantines(context.Background())
	require.NoError(t, err)
	require.Equal(t, QuarantineActive, claims[0].State)
}

func TestImageQuarantineRecoversManifestBeforeRename(t *testing.T) {
	m, p, name := newQuarantineTestManager(t)
	ref, err := ParseNormalizedRef(name)
	require.NoError(t, err)
	manifest := &imageQuarantineManifest{ClaimID: "rename-crash", Token: "token", Image: ImageIdentity{Repository: ref.Repository(), Digest: "sha256:" + ref.DigestHex()}, State: QuarantineActive, CreatedAt: time.Now().UTC()}
	require.NoError(t, m.writeImageQuarantine(manifest))
	claims, err := m.ListImageQuarantines(context.Background())
	require.NoError(t, err)
	require.Equal(t, QuarantineActive, claims[0].State)
	_, err = os.Stat(digestDir(p, ref.Repository(), ref.DigestHex()))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(m.imageQuarantinePayload("rename-crash"))
	require.NoError(t, err)
}

func TestImageQuarantineRejectsActiveReferenceBeforeRename(t *testing.T) {
	m, _, name := newQuarantineTestManager(t)
	_, err := m.QuarantineImage(context.Background(), name, "active", func(context.Context, ImageIdentity) error { return ErrInUse })
	require.ErrorIs(t, err, ErrInUse)
	_, err = m.GetImage(context.Background(), name)
	require.NoError(t, err)
}
