package agent

import (
	"bytes"
	"io"
	"testing"
)

func TestFrames(t *testing.T) {
	var b bytes.Buffer
	if err := WriteFrame(&b, FrameData, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(&b, FrameResize, ResizePayload(24, 80)); err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(&b, FrameExit, ExitPayload(-1)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, MaxFrame)
	typ, p, err := ReadFrame(&b, buf)
	if err != nil || typ != FrameData || string(p) != "hi" {
		t.Fatalf("data frame = %d %q %v", typ, p, err)
	}
	typ, p, err = ReadFrame(&b, buf)
	if err != nil || typ != FrameResize || !bytes.Equal(p, []byte{0, 24, 0, 80}) {
		t.Fatalf("resize frame = %d %v %v", typ, p, err)
	}
	typ, p, err = ReadFrame(&b, buf)
	if err != nil || typ != FrameExit {
		t.Fatalf("exit frame = %d %v %v", typ, p, err)
	}
	if code, err := ExitStatus(p); err != nil || code != -1 {
		t.Fatalf("exit status = %d %v", code, err)
	}

	if err := WriteFrame(io.Discard, FrameData, make([]byte, MaxFrame+1)); err == nil {
		t.Error("WriteFrame took an oversized payload")
	}
	// A peer announcing an oversized frame is refused before it is read.
	huge := []byte{FrameData, 0xff, 0xff, 0xff, 0xff}
	if _, _, err := ReadFrame(bytes.NewReader(huge), buf); err == nil {
		t.Error("ReadFrame took an oversized frame")
	}
}
