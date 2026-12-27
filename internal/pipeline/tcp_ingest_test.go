package pipeline

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"os/exec"
	"testing"
	"time"

	"phonecam/internal/config"
	"phonecam/internal/state"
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

func TestAndroidTCPIngestToFFmpegPreview(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}

	// Generate a real Annex-B H.264 stream with periodic keyframes (-g 5) simulating 1s IDR intervals.
	genCmd := exec.Command(ffmpegPath,
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=15",
		"-frames:v", "15",
		"-g", "5",
		"-pix_fmt", "yuv420p",
		"-c:v", "libx264", "-tune", "zerolatency", "-f", "h264", "pipe:1",
	)
	h264Bytes, err := genCmd.Output()
	if err != nil || len(h264Bytes) == 0 {
		t.Skipf("libx264 sample generation unavailable: %v", err)
	}

	cfg := config.Default()
	cfg.FFmpegBin = ffmpegPath
	cfg.IngestAddr = "127.0.0.1:0"

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	cfg.IngestAddr = addr

	store := state.NewStore("/dev/video_nonexistent_test", 320, 180, 15, 4000, false)
	aiStage := NewModularBackgroundStage(cfg.AIWorkerSocket, cfg.BackgroundsDir)
	preview := NewPreviewHub()
	mgr := NewManager(cfg, store, aiStage, preview)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	if err := mgr.StartAndroidIngestServer(ctx); err != nil {
		t.Fatalf("StartAndroidIngestServer failed: %v", err)
	}

	sub := preview.Subscribe()
	defer preview.Unsubscribe(sub)

	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial android ingest failed: %v", err)
	}

	var hdr [5]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(len(h264Bytes)))
	hdr[4] = FrameFlagConfig | FrameFlagKeyframe
	_, _ = conn.Write(hdr[:])
	_, _ = conn.Write(h264Bytes)
	_ = conn.Close()

	select {
	case frame := <-sub:
		if len(frame) < 4 || frame[0] != 0xFF || frame[1] != 0xD8 {
			t.Fatalf("expected valid JPEG SOI frame, got %d bytes", len(frame))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for MJPEG frame from Android TCP H.264 pipeline")
	}
	mgr.Stop()
}
