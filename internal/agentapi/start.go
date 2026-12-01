package agentapi

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

// Start binds every exact private address before reporting readiness. All four
// IPv4/IPv6 listeners share the same connection and operation budgets. A bind or
// serve failure closes the entire set, with no partially available API.
func (s *Service) Start(ctx context.Context, bind, peers []netip.Addr) (<-chan error, error) {
	if len(bind) == 0 || len(bind) > 2 || len(peers) == 0 || len(peers) > 2 {
		return nil, errors.New("agent API addresses required")
	}
	type endpoint struct {
		ln    net.Listener
		agent bool
	}
	var endpoints []endpoint
	closeAll := func() {
		for _, e := range endpoints {
			_ = e.ln.Close()
		}
	}
	var lc net.ListenConfig
	for _, ip := range bind {
		if !ip.IsPrivate() || ip.Is4In6() || ip.Zone() != "" {
			closeAll()
			return nil, errors.New("agent API binds must be private IP literals")
		}
		for _, port := range []uint16{8081, 8082} {
			ln, err := lc.Listen(ctx, "tcp", netip.AddrPortFrom(ip, port).String())
			if err != nil {
				closeAll()
				return nil, errors.New("agent API private listener unavailable")
			}
			endpoints = append(endpoints, endpoint{ln, port == 8081})
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	results := make(chan error, len(endpoints))
	done := make(chan error, 1)
	for _, e := range endpoints {
		go func() { results <- s.Serve(ctx, e.ln, peers, e.agent) }()
	}
	go func() {
		defer cancel()
		defer close(done)
		defer closeAll()
		var first error
		for range endpoints {
			err := <-results
			if err != nil && first == nil {
				first = err
				cancel()
				closeAll()
			}
		}
		done <- first
	}()
	return done, nil
}
