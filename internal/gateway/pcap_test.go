package gateway

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A full capture ends with a whole frame, and stays closed: a smaller frame
// that would still fit must not leave a gap before it.
func TestPcapCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.pcap")
	p, err := newPcapWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	p.max = 24 + 2*(16+100) + 50
	for i := range 5 {
		p.write(bytes.Repeat([]byte{byte(i)}, 100))
	}
	p.write([]byte("small"))
	if p.dropped != 4 {
		t.Errorf("dropped = %d, want 4", p.dropped)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = data[24:]
	for i := range 2 {
		if len(data) < 116 || binary.LittleEndian.Uint32(data[8:]) != 100 || data[16] != byte(i) {
			t.Fatalf("frame %d is not whole: % x", i, data[:min(len(data), 20)])
		}
		data = data[116:]
	}
	if len(data) != 0 {
		t.Errorf("%d bytes after the last frame", len(data))
	}
}

// Frames reach the file soon, not only on Close, which a crash skips.
func TestPcapFlushes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.pcap")
	p, err := newPcapWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	for i := range 2 { // again after the first flush
		p.write(make([]byte, 100))
		want := int64(24 + (i+1)*(16+100))
		deadline := time.Now().Add(captureFlushDelay + 5*time.Second)
		for {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("file holds %d bytes, want %d", info.Size(), want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}
