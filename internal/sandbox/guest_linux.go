package sandbox

import (
	"context"
	"errors"
	"fmt"
	"time"

	"runner/internal/guest"
)

func awaitAgent(ctx context.Context, socket string, exited <-chan struct{}) (time.Duration, error) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var unavailable error
wait:
	for ctx.Err() == nil {
		select {
		case <-exited:
			return 0, errors.New("VMM exited before guest handshake")
		default:
		}
		started := time.Now()
		err := guest.Probe(ctx, socket)
		if !errors.Is(err, guest.ErrUnavailable) {
			select {
			case <-exited:
				return 0, errors.New("VMM exited during guest handshake")
			default:
			}
			if err != nil {
				return 0, fmt.Errorf("guest handshake: %w", err)
			}
			return time.Since(started), nil
		}
		unavailable = err
		select {
		case <-exited:
			return 0, errors.New("VMM exited before guest handshake")
		case <-ctx.Done():
			break wait
		case <-ticker.C:
		}
	}
	if unavailable != nil {
		return 0, fmt.Errorf("await guest agent: %w (last probe: %w)", ctx.Err(), unavailable)
	}
	return 0, fmt.Errorf("await guest agent: %w", ctx.Err())
}
