package desiredstate

import (
	"context"
	"log/slog"
	"time"
)

// Run has one builder and a one-slot hint channel. At most one publication starts
// per second, including reconnect/floods. Periodic reconciliation recovers lost
// notifications and performs the daily due check. ticks is injected by tests;
// production passes nil for the fixed one-second clock.
func (p *Publisher) Run(ctx context.Context, ticks <-chan time.Time, log *slog.Logger) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if ticks == nil {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		ticks = t.C
	}
	notifications := p.Notifications
	if notifications == nil {
		notifications = p.Store
	}
	wake := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			l, err := notifications.ListenDesiredState(ctx)
			if err == nil {
				select {
				case wake <- struct{}{}:
				default:
				}
				for ctx.Err() == nil {
					if err = l.Wait(ctx); err != nil {
						break
					}
					select {
					case wake <- struct{}{}:
					default:
					}
				}
				l.Close(ctx)
			}
			if ctx.Err() != nil {
				return
			}
			t := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	}()
	defer func() { cancel(); <-done }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now, ok := <-ticks:
			if !ok {
				return nil
			}
			select {
			case <-wake:
			default:
			}
			if _, err := p.Publish(ctx, now); err != nil && ctx.Err() == nil && log != nil {
				log.Warn("desired state not ready", "code", "publication_invalid")
			}
		}
	}
}
