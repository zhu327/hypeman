package guest

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/kernel/hypeman/lib/hypervisor"
)

// MaxSecretFileSize caps a single delivered secret value (env-sized secrets;
// larger payloads belong to volumes, not the delivery gate).
const MaxSecretFileSize = 1 << 20

var secretEnvNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// DeliverSecretsOptions configures DeliverSecretFiles.
type DeliverSecretsOptions struct {
	// Dir is the guest directory receiving the files; it must match the
	// instance's SecretDelivery.Dir (mounted as tmpfs by guest init).
	Dir string
	// Files maps secret file name to content. Names must be valid bare env
	// keys (validated host-side before anything touches the guest).
	Files map[string][]byte
	// FileMode is the mode for delivered files (e.g. 0o400).
	FileMode uint32
	// MarkerFile is the absolute path of the release marker, written LAST so
	// its appearance atomically releases the entrypoint gate.
	MarkerFile string
	// WaitForAgent bounds the total retry budget for "VM still booting"
	// failures (vsock dial errors, agent not yet serving). The ctx deadline,
	// when earlier, also applies.
	WaitForAgent time.Duration
}

// DeliverSecretFiles writes secret files into the guest over the vsock guest
// channel and drops the release marker, releasing the entrypoint gate set by
// SecretDelivery. The whole sequence is idempotent (files are truncated and
// rewritten on retry); it retries until the agent is reachable within the
// WaitForAgent budget. Secret values never appear in errors or logs.
func DeliverSecretFiles(ctx context.Context, dialer hypervisor.VsockDialer, opts DeliverSecretsOptions) error {
	if opts.Dir == "" || opts.MarkerFile == "" {
		return fmt.Errorf("deliver secrets: dir and marker file are required")
	}
	names := make([]string, 0, len(opts.Files))
	for name, data := range opts.Files {
		if !secretEnvNameRe.MatchString(name) {
			return fmt.Errorf("deliver secrets: file name %q is not a valid secret key", name)
		}
		if len(data) > MaxSecretFileSize {
			return fmt.Errorf("deliver secrets: file %q exceeds %d bytes", name, MaxSecretFileSize)
		}
		names = append(names, name)
	}
	sort.Strings(names) // deterministic delivery order

	budget := opts.WaitForAgent
	if budget <= 0 {
		budget = 30 * time.Second
	}
	deadline := time.Now().Add(budget)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	for {
		err := deliverSecretFilesOnce(ctx, dialer, opts, names)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("deliver secrets: %w (budget exhausted)", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("deliver secrets: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func deliverSecretFilesOnce(ctx context.Context, dialer hypervisor.VsockDialer, opts DeliverSecretsOptions, names []string) error {
	grpcConn, err := GetOrCreateConn(ctx, dialer)
	if err != nil {
		return fmt.Errorf("get grpc connection: %w", err)
	}
	client := NewGuestServiceClient(grpcConn)

	// Ensure the target dir exists (idempotent; guest init normally mounts
	// the tmpfs before the agent starts).
	if err := writeGuestFile(ctx, client, opts.Dir, 0o700, true, nil); err != nil {
		return fmt.Errorf("ensure dir: %w", err)
	}
	for _, name := range names {
		if err := writeGuestFile(ctx, client, opts.Dir+"/"+name, opts.FileMode, false, opts.Files[name]); err != nil {
			return fmt.Errorf("write file %q: %w", name, err)
		}
	}
	// Marker last: its appearance releases the gate.
	if err := writeGuestFile(ctx, client, opts.MarkerFile, opts.FileMode, false, nil); err != nil {
		return fmt.Errorf("write marker: %w", err)
	}
	return nil
}

func writeGuestFile(ctx context.Context, client GuestServiceClient, path string, mode uint32, isDir bool, data []byte) error {
	stream, err := client.CopyToGuest(ctx)
	if err != nil {
		return fmt.Errorf("start copy stream: %w", err)
	}
	if err := stream.Send(&CopyToGuestRequest{
		Request: &CopyToGuestRequest_Start{
			Start: &CopyToGuestStart{
				Path:  path,
				Mode:  mode,
				IsDir: isDir,
				Size:  int64(len(data)),
			},
		},
	}); err != nil {
		return fmt.Errorf("send start: %w", err)
	}
	if len(data) > 0 {
		if err := stream.Send(&CopyToGuestRequest{
			Request: &CopyToGuestRequest_Data{Data: data},
		}); err != nil {
			return fmt.Errorf("send data: %w", err)
		}
	}
	if err := stream.Send(&CopyToGuestRequest{
		Request: &CopyToGuestRequest_End{End: &CopyToGuestEnd{}},
	}); err != nil {
		return fmt.Errorf("send end: %w", err)
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		return fmt.Errorf("receive response: %w", err)
	}
	if !resp.Success {
		return fmt.Errorf("copy failed: %s", resp.Error)
	}
	return nil
}
