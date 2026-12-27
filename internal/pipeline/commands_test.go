package pipeline

import (
	"bytes"
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"phonecam/internal/config"
	"phonecam/internal/state"
)

func TestBuildV4L2SetupCommand(t *testing.T) {
	cmd := BuildV4L2SetupCommand("/dev/video10")
	joined := strings.Join(cmd, " ")
	for _, want := range []string{"modprobe", "v4l2loopback", "video_nr=10", "exclusive_caps=1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in v4l2 setup command %q", want, joined)
		}
	}
}

func TestBuildScrcpyUSBAndWiFiCommands(t *testing.T) {
	cfg := config.Default()
	st := state.NewStore("/dev/video10", 1920, 1080, 60, 16000, false).Snapshot()

	// USB v4l2 sink mode
	st.Connection.Mode = state.ModeUSB
	usbCmd := BuildScrcpyCommand(cfg.ScrcpyBin, st, false)
	for _, flag := range []string{"--video-source=camera", "--camera-id=0", "--camera-size=1920x1080", "--camera-fps=30", "--select-usb", "--v4l2-sink=/dev/video10"} {
		if !slices.Contains(usbCmd.Args, flag) {
			t.Fatalf("missing USB scrcpy flag %q in %v", flag, usbCmd.Args)
		}
	}

	// Wireless Debugging mDNS TLS serial fallback
	st.Connection.Mode = state.ModeWiFi
	st.Connection.USBSerial = "adb-GI5LD6QKHYTG5XAE-lP2lVE._adb-tls-connect._tcp"
	tlsCmd := BuildScrcpyCommand(cfg.ScrcpyBin, st, false)
	if !slices.Contains(tlsCmd.Args, "--serial") || !slices.Contains(tlsCmd.Args, st.Connection.USBSerial) {
		t.Fatalf("expected --serial <tls> in %v", tlsCmd.Args)
	}
}

func TestBuildPipelinePlanRTSPAndFilterGraph(t *testing.T) {
	cfg := config.Default()
	store := state.NewStore("/dev/video10", 1920, 1080, 60, 16000, false)
	st := store.Update(func(s *state.CameraState) {
		s.Connection.Mode = state.ModeRTSP
		s.Connection.StreamURL = "rtsp://10.0.0.5:8554/cam"
		s.Adjustments.Exposure = 0.25
		s.Adjustments.WhiteBalance = 4200
		s.Adjustments.Zoom = 1.5
		s.Adjustments.Sharpness = 0.35
		s.Adjustments.Vignette = 0.35
		s.Effects.ColorLUT = state.LUTCinematic
		s.Effects.FilmGrain = 0.25
		s.Effects.Rotation = 90
		s.Effects.FlipH = true
		s.Background.Mode = state.BGSoftBlur
	})

	aiStage := NewModularBackgroundStage(cfg.AIWorkerSocket, cfg.BackgroundsDir)
	plan := BuildPipelinePlan(cfg, st, aiStage, true)

	if plan.PipedIngest || plan.Ingest != nil {
		t.Fatalf("expected direct FFmpeg ingest for RTSP mode, got %+v", plan.Ingest)
	}
	if !strings.Contains(plan.Filter.Shell, "rtsp://10.0.0.5:8554/cam") {
		t.Fatalf("expected RTSP URL in ffmpeg command: %s", plan.Filter.Shell)
	}
	if !strings.Contains(plan.Filter.Shell, "/dev/video10") {
		t.Fatalf("expected /dev/video10 output in ffmpeg command: %s", plan.Filter.Shell)
	}
	for _, token := range []string{"boxblur=6:1", "transpose=1", "hflip", "crop=iw/1.500", "scale=1080:1920", "colorbalance=", "unsharp=", "vignette=", "noise=alls=", "split=2[v4l2_raw][prev_raw]"} {
		if !strings.Contains(plan.FilterGraph, token) {
			t.Fatalf("expected %q in filter graph: %s", token, plan.FilterGraph)
		}
	}
}

func TestBuildAndroidLowLatencyFlags(t *testing.T) {
	cfg := config.Default()
	st := state.NewStore("/dev/video10", 1920, 1080, 30, 5000, false).Snapshot()
	aiStage := NewModularBackgroundStage(cfg.AIWorkerSocket, cfg.BackgroundsDir)

	plan := BuildAndroidPlan(cfg, st, aiStage, true, "h264")
	wantInputPrefix := "-fflags nobuffer -flags low_delay -probesize 32 -analyzeduration 0 -avioflags direct"
	if !strings.Contains(plan.Filter.Shell, wantInputPrefix) {
		t.Fatalf("expected low-latency input flags %q in %s", wantInputPrefix, plan.Filter.Shell)
	}
	if !strings.Contains(plan.Filter.Shell, "-threads 0") {
		t.Fatalf("expected -threads 0 in %s", plan.Filter.Shell)
	}
	if strings.Count(plan.Filter.Shell, "-flush_packets 1") != 2 {
		t.Fatalf("expected -flush_packets 1 on both outputs in %s", plan.Filter.Shell)
	}
	if strings.Contains(plan.FilterGraph, "eq=") || strings.Contains(plan.FilterGraph, "unsharp=") || strings.Contains(plan.FilterGraph, "boxblur=") {
		t.Fatalf("expected default passthrough graph with zero filters, got: %s", plan.FilterGraph)
	}
	if !strings.Contains(plan.FilterGraph, "[v4l2_raw]format=yuv420p[out_v4l2]") {
		t.Fatalf("expected fast yuv420p passthrough for /dev/video10, got: %s", plan.FilterGraph)
	}
}

func TestFFmpegExecutesGeneratedFilterGraphInDemoMode(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed in test environment")
	}

	cfg := config.Default()
	cfg.FFmpegBin = ffmpegPath
	aiStage := NewModularBackgroundStage(cfg.AIWorkerSocket, cfg.BackgroundsDir)

	for _, bgMode := range []state.BackgroundMode{state.BGNone, state.BGSoftBlur, state.BGHeavyBlur, state.BGCustomImage} {
		t.Run(string(bgMode), func(t *testing.T) {
			store := state.NewStore("/dev/video10", 640, 360, 15, 4000, true)
			st := store.Update(func(s *state.CameraState) {
				s.Adjustments.Exposure = 0.2
				s.Adjustments.WhiteBalance = 6500
				s.Adjustments.Zoom = 1.25
				s.Adjustments.Vignette = 0.3
				s.Effects.ColorLUT = state.LUTWarmFilm
				s.Effects.FilmGrain = 0.2
				s.Background.Mode = bgMode
			})

			plan := BuildPipelinePlan(cfg, st, aiStage, true)
			args := append([]string{"-y"}, plan.Filter.Args...)
			for i := range args {
				if args[i] == "/dev/video10" {
					// Redirect v4l2 output to null muxer in headless unit test.
					args[i-4] = "null"
					args[i] = "-"
					// Remove -pix_fmt yuv420p args before -f null by replacing "-pix_fmt" with "-f"?
				}
			}
			// Build clean test invocation testing both [out_v4l2] null and [out_preview] MJPEG.
			testArgs := []string{"-y", "-hide_banner", "-loglevel", "warning",
				"-f", "lavfi", "-t", "0.5", "-i", "testsrc2=size=640x360:rate=15",
				"-filter_complex", plan.FilterGraph,
				"-map", "[out_v4l2]", "-frames:v", "2", "-f", "null", "-",
				"-map", "[out_preview]", "-strict", "unofficial", "-f", "image2pipe", "-vcodec", "mjpeg", "-flush_packets", "1", "-frames:v", "2", "pipe:1",
			}
			_ = args

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, plan.Filter.Binary, testArgs...)
			var out, errBuf bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &errBuf
			if runErr := cmd.Run(); runErr != nil {
				t.Fatalf("ffmpeg demo filter execution (%s) failed: %v\nstderr: %s", bgMode, runErr, errBuf.String())
			}

			hub := NewPreviewHub()
			var count int
			if err := ReadMJPEGStream(&out, hub, func(int) { count++ }); err != nil {
				t.Fatalf("ReadMJPEGStream (%s) failed: %v", bgMode, err)
			}
			if count != 2 {
				t.Fatalf("expected 2 JPEG frames (%s), got %d", bgMode, count)
			}
		})
	}
}
