package config

import (
	"flag"
	"os"
)

// Config holds runtime configuration for the virtual camera controller.
type Config struct {
	ListenAddr     string
	IngestAddr     string
	DiscoveryPort  int
	V4L2Device     string
	ScrcpyBin      string
	ADBBin         string
	FFmpegBin      string
	V4L2CtlBin     string
	GStreamerBin   string
	AIWorkerSocket string
	BackgroundsDir string
	DemoMode       bool
	DefaultWidth   int
	DefaultHeight  int
	DefaultFPS     int
	DefaultBitrate int // kbps
}

// Default returns sensible Linux defaults for phonecam.
func Default() Config {
	return Config{
		ListenAddr:     envOr("PHONECAM_ADDR", ":8090"),
		IngestAddr:     envOr("PHONECAM_INGEST_ADDR", ":9000"),
		DiscoveryPort:  9001,
		V4L2Device:     envOr("PHONECAM_V4L2_DEVICE", "/dev/video10"),
		ScrcpyBin:      envOr("PHONECAM_SCRCPY_BIN", "scrcpy"),
		ADBBin:         envOr("PHONECAM_ADB_BIN", "adb"),
		FFmpegBin:      envOr("PHONECAM_FFMPEG_BIN", "ffmpeg"),
		V4L2CtlBin:     envOr("PHONECAM_V4L2CTL_BIN", "v4l2-ctl"),
		GStreamerBin:   envOr("PHONECAM_GST_BIN", "gst-launch-1.0"),
		AIWorkerSocket: envOr("PHONECAM_AI_SOCKET", "/tmp/phonecam-ai.sock"),
		BackgroundsDir: envOr("PHONECAM_BACKGROUNDS_DIR", "./backgrounds"),
		DemoMode:       false,
		DefaultWidth:   1920,
		DefaultHeight:  1080,
		DefaultFPS:     60,
		DefaultBitrate: 16000,
	}
}

// ParseFlags parses CLI flags into a Config starting from Default().
func ParseFlags() Config {
	cfg := Default()
	flag.StringVar(&cfg.ListenAddr, "addr", cfg.ListenAddr, "HTTP and WebSocket listen address")
	flag.StringVar(&cfg.IngestAddr, "ingest-addr", cfg.IngestAddr, "TCP listen address for Android companion raw H.264 stream")
	flag.IntVar(&cfg.DiscoveryPort, "discovery-port", cfg.DiscoveryPort, "UDP port for zero-config LAN discovery")
	flag.StringVar(&cfg.V4L2Device, "device", cfg.V4L2Device, "Target v4l2loopback video device path")
	flag.StringVar(&cfg.ScrcpyBin, "scrcpy", cfg.ScrcpyBin, "Path to scrcpy binary")
	flag.StringVar(&cfg.ADBBin, "adb", cfg.ADBBin, "Path to adb binary")
	flag.StringVar(&cfg.FFmpegBin, "ffmpeg", cfg.FFmpegBin, "Path to ffmpeg binary")
	flag.StringVar(&cfg.AIWorkerSocket, "ai-socket", cfg.AIWorkerSocket, "Unix socket path for external AI segmentation worker")
	flag.StringVar(&cfg.BackgroundsDir, "backgrounds", cfg.BackgroundsDir, "Directory containing custom background images")
	flag.BoolVar(&cfg.DemoMode, "demo", cfg.DemoMode, "Start in synthetic demo stream mode (no phone required)")
	flag.IntVar(&cfg.DefaultWidth, "width", cfg.DefaultWidth, "Default capture width")
	flag.IntVar(&cfg.DefaultHeight, "height", cfg.DefaultHeight, "Default capture height")
	flag.IntVar(&cfg.DefaultFPS, "fps", cfg.DefaultFPS, "Default capture frame rate")
	flag.IntVar(&cfg.DefaultBitrate, "bitrate", cfg.DefaultBitrate, "Default video bitrate in kbps")
	flag.Parse()
	return cfg
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
