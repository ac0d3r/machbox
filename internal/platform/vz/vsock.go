package vz

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/ac0d3r/machbox/internal/agent"
)

// DialAgent connects to the guest agent.
func (m *Machine) DialAgent(ctx context.Context) (net.Conn, error) {
	c, err := m.connectVsock(ctx, agent.DefaultVsockPort)
	if err != nil {
		return nil, err
	}
	if m.wrap != nil {
		c = m.wrap(c)
	}
	return c, nil
}

// connectVsock dials the guest agent AF_VSOCK listener (host → guest) via
// Virtualization.framework. Calls are serialized for the lifetime of each
// Connect: overlapping Connects during ShowGraphic have SIGTRAPed.
func (m *Machine) connectVsock(ctx context.Context, port uint32) (net.Conn, error) {
	m.vsockMu.Lock()
	defer m.vsockMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("connect to guest port %d: %w", port, err)
	}

	devices := m.vm.SocketDevices()
	if len(devices) == 0 {
		return nil, errors.New("no virtio socket device available")
	}

	type result struct {
		conn net.Conn
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		conn, err := devices[0].Connect(port)
		if err != nil {
			ch <- result{err: fmt.Errorf("connect to guest port %d: %w", port, err)}
			return
		}
		ch <- result{conn: conn}
	}()

	select {
	case <-ctx.Done():
		// Drain Connect before unlocking so the next Dial cannot overlap.
		r := <-ch
		if r.conn != nil {
			_ = r.conn.Close()
		}
		return nil, fmt.Errorf("connect to guest port %d: %w", port, ctx.Err())
	case r := <-ch:
		return r.conn, r.err
	}
}
