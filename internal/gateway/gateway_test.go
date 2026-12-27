package gateway

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A guest that keeps sending and never reads must not block the gateway:
// here ARP requests, allowed under every policy, whose replies pile up.
func TestCloseWithGuestNotReading(t *testing.T) {
	g, err := Start(Options{})
	if err != nil {
		t.Fatal(err)
	}
	fd := int(g.VMFile().Fd())
	if err := unix.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	arp := []byte{
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x52, 0x54, 0, 1, 2, 3, 0x08, 0x06,
		0, 1, 8, 0, 6, 4, 0, 1, // request, IPv4 over Ethernet
		0x52, 0x54, 0, 1, 2, 3, 192, 168, 127, 2,
		0, 0, 0, 0, 0, 0, 192, 168, 127, 1,
	}
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); {
		if _, err := unix.Write(fd, arp); err != nil {
			time.Sleep(time.Millisecond) // full
		}
	}

	done := make(chan error, 1)
	go func() { done <- g.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Close = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close is blocked")
	}
}
