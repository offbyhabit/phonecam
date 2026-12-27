package pipeline

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestReadFramedH264Stream(t *testing.T) {
	var wire bytes.Buffer
	writePacket := func(flags byte, payload []byte) {
		var hdr [5]byte
		binary.BigEndian.PutUint32(hdr[0:4], uint32(len(payload)))
		hdr[4] = flags
		wire.Write(hdr[:])
		wire.Write(payload)
	}

	sps := []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0x00, 0x1E}
	idr := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84, 0x21}
	writePacket(FrameFlagConfig, sps)
	writePacket(FrameFlagKeyframe, idr)

	var out bytes.Buffer
	if err := ReadFramedH264Stream(&wire, &out); err != nil {
		t.Fatalf("ReadFramedH264Stream failed: %v", err)
	}

	want := append(append([]byte(nil), sps...), idr...)
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("got %x, want %x", out.Bytes(), want)
	}
}
