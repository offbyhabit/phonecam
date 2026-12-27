package pipeline

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"phonecam/internal/config"
	"phonecam/internal/state"
)

var cudaCheckOnce sync.Map

// SupportsCUDA reports whether the host exposes /dev/nvidia0 and FFmpeg supports CUDA hwaccel.
func SupportsCUDA(ffmpegBin string) bool {
	if ffmpegBin == "" {
		return false
	}
	if v, ok := cudaCheckOnce.Load(ffmpegBin); ok {
		return v.(bool)
	}
	supported := false
	if _, err := os.Stat("/dev/nvidia0"); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, err := exec.CommandContext(ctx, ffmpegBin, "-hide_banner", "-hwaccels").CombinedOutput()
		cancel()
		if err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				if strings.TrimSpace(line) == "cuda" {
					supported = true
					break
				}
			}
		}
	}
	cudaCheckOnce.Store(ffmpegBin, supported)
	return supported
}

// HasActiveEffects reports whether any image adjustment, look, orientation, or background filter is active.
func HasActiveEffects(st state.CameraState) bool {
	adj := st.Adjustments
	fx := st.Effects
	if st.Background.Mode != state.BGNone && st.Background.Mode != "" {
		return true
	}
	if fx.Rotation != 0 || fx.FlipH || (fx.ColorLUT != state.LUTNone && fx.ColorLUT != "") || fx.FilmGrain > 0.01 {
		return true
	}
	return math.Abs(adj.Exposure) > 0.01 ||
		math.Abs(adj.Brightness) > 0.01 ||
		math.Abs(adj.Contrast-1.0) > 0.01 ||
		math.Abs(adj.Saturation-1.0) > 0.01 ||
		adj.Zoom > 1.01 ||
		adj.WhiteBalance != 5600 ||
		adj.Sharpness > 0.02 ||
		adj.Vignette > 0.01
}

// CommandSpec represents an executable invocation plus its human-readable shell line.
type CommandSpec struct {
	Binary string   `json:"binary"`
	Args   []string `json:"args"`
	Shell  string   `json:"shell"`
}

// PipelinePlan describes the full ingest -> filter -> v4l2/preview command setup.
type PipelinePlan struct {
	Mode           state.ConnectionMode `json:"mode"`
	PreCommands    []CommandSpec        `json:"preCommands,omitempty"`
	Ingest         *CommandSpec         `json:"ingest,omitempty"`
	Filter         CommandSpec          `json:"filter"`
	PipedIngest    bool                 `json:"pipedIngest"`
	V4L2SinkIngest bool                 `json:"v4l2SinkIngest"`
	FilterGraph    string               `json:"filterGraph"`
}

// BuildADBDevicesCommand builds `adb devices -l`.
func BuildADBDevicesCommand(adbBin string) CommandSpec {
	args := []string{"devices", "-l"}
	return CommandSpec{
		Binary: adbBin,
		Args:   args,
		Shell:  formatShell(adbBin, args),
	}
}

// BuildADBTCPIPCommand enables ADB over TCP/IP on a USB-connected phone.
func BuildADBTCPIPCommand(adbBin, serial string, port int) CommandSpec {
	args := []string{}
	if serial != "" {
		args = append(args, "-s", serial)
	}
	args = append(args, "tcpip", fmt.Sprintf("%d", port))
	return CommandSpec{
		Binary: adbBin,
		Args:   args,
		Shell:  formatShell(adbBin, args),
	}
}

// BuildADBConnectCommand connects ADB to a smartphone over WiFi.
func BuildADBConnectCommand(adbBin, ip string, port int) CommandSpec {
	target := fmt.Sprintf("%s:%d", ip, port)
	args := []string{"connect", target}
	return CommandSpec{
		Binary: adbBin,
		Args:   args,
		Shell:  formatShell(adbBin, args),
	}
}

// BuildScrcpyCameraArgs builds scrcpy CLI flags for camera capture over USB or WiFi.
// When pipeToStdout is true, scrcpy writes an MKV H.264 stream to stdout for FFmpeg ingestion;
// otherwise it can target v4l2loopback directly via --v4l2-sink.
func BuildScrcpyCameraArgs(st state.CameraState, pipeToStdout bool) []string {
	args := []string{
		"--video-source=camera",
		"--camera-id=0",
		"--camera-size=1920x1080",
		"--camera-fps=30",
		fmt.Sprintf("--video-bit-rate=%dK", st.Telemetry.BitrateKbps),
		"--no-audio",
		"--no-window",
	}

	switch st.Connection.Mode {
	case state.ModeUSB:
		if st.Connection.USBSerial != "" {
			args = append(args, "--serial", st.Connection.USBSerial)
		} else {
			args = append(args, "--select-usb")
		}
	case state.ModeWiFi:
		if st.Connection.USBSerial != "" && (strings.Contains(st.Connection.USBSerial, "._adb-tls-connect._tcp") || strings.Contains(st.Connection.USBSerial, ":")) {
			args = append(args, "--serial", st.Connection.USBSerial)
		} else if st.Connection.WiFiIP != "" {
			args = append(args, fmt.Sprintf("--tcpip=%s:%d", st.Connection.WiFiIP, st.Connection.WiFiPort))
		} else {
			args = append(args, "--select-tcpip")
		}
	}

	if pipeToStdout {
		args = append(args, "--record=-", "--record-format=mkv")
	} else {
		args = append(args, fmt.Sprintf("--v4l2-sink=%s", st.Connection.V4L2Device))
	}

	return args
}

// BuildScrcpyCommand builds the CommandSpec for scrcpy camera capture.
func BuildScrcpyCommand(scrcpyBin string, st state.CameraState, pipeToStdout bool) CommandSpec {
	args := BuildScrcpyCameraArgs(st, pipeToStdout)
	return CommandSpec{
		Binary: scrcpyBin,
		Args:   args,
		Shell:  formatShell(scrcpyBin, args),
	}
}

// BuildFilterGraph constructs the FFmpeg filter_complex graph combining:
// 1. Passthrough fast path when all Image/Look/Matte controls are at default values
// 2. Clean split before heavy filters so /dev/video10 receives real FFmpeg effects while
//    Web UI preview stays lightweight and renders effects on the GPU at 60fps.
func BuildFilterGraph(st state.CameraState, aiStage BackgroundStage, writeV4L2 bool) (extraInputs []string, graph string) {
	w := st.Telemetry.Width
	h := st.Telemetry.Height
	adj := st.Adjustments
	fx := st.Effects

	if !HasActiveEffects(st) {
		if writeV4L2 {
			return nil, "[0:v]split=2[v4l2_raw][prev_raw];[v4l2_raw]format=yuv420p[out_v4l2];[prev_raw]scale=960:-2:flags=fast_bilinear,format=yuvj420p[out_preview]"
		}
		return nil, "[0:v]scale=960:-2:flags=fast_bilinear,format=yuvj420p[out_preview]"
	}

	if !writeV4L2 {
		return nil, "[0:v]scale=960:-2:flags=fast_bilinear,format=yuvj420p[out_preview]"
	}

	var chains []string
	chains = append(chains, "[0:v]split=2[v4l2_raw][prev_raw]")
	currentPad := "v4l2_raw"

	// Stage 1: Modular AI Background Removal / Blur / Replacement on /dev/video10 branch.
	if aiStage != nil {
		inputs, aiFilter, active := aiStage.FilterGraph(currentPad, "bg_out", st.Background, w, h)
		if active && aiFilter != "" {
			extraInputs = append(extraInputs, inputs...)
			chains = append(chains, aiFilter)
			currentPad = "bg_out"
		}
	}

	// Stage 2: Image adjustments & effects filter chain on /dev/video10 branch.
	var filters []string

	switch fx.Rotation {
	case 90:
		filters = append(filters, "transpose=1")
	case 180:
		filters = append(filters, "hflip,vflip")
	case 270:
		filters = append(filters, "transpose=2")
	}

	if fx.FlipH {
		filters = append(filters, "hflip")
	}

	outW, outH := w, h
	if fx.Rotation == 90 || fx.Rotation == 270 {
		outW, outH = h, w
	}

	// Digital Zoom via centered crop + Lanczos upscale back to oriented WxH.
	if adj.Zoom > 1.01 {
		filters = append(filters, fmt.Sprintf(
			"crop=iw/%.3f:ih/%.3f:(iw-iw/%.3f)/2:(ih-ih/%.3f)/2,scale=%d:%d:flags=lanczos",
			adj.Zoom, adj.Zoom, adj.Zoom, adj.Zoom, outW, outH,
		))
	}

	// Exposure + Brightness + Contrast + Saturation.
	combinedBrightness := clampVal(adj.Brightness+adj.Exposure*0.22, -1.0, 1.0)
	gamma := clampVal(1.0+adj.Exposure*0.45, 0.4, 2.2)
	if math.Abs(combinedBrightness) > 0.005 || math.Abs(adj.Contrast-1.0) > 0.005 || math.Abs(adj.Saturation-1.0) > 0.005 || math.Abs(gamma-1.0) > 0.005 {
		filters = append(filters, fmt.Sprintf(
			"eq=brightness=%.3f:contrast=%.3f:saturation=%.3f:gamma=%.3f",
			combinedBrightness, adj.Contrast, adj.Saturation, gamma,
		))
	}

	// White balance approximation relative to 5600K daylight neutral.
	if adj.WhiteBalance != 5600 {
		shift := float64(adj.WhiteBalance-5600) / 3000.0
		rs := clampVal(shift*0.18, -0.35, 0.35)
		bs := clampVal(-shift*0.18, -0.35, 0.35)
		filters = append(filters, fmt.Sprintf("colorbalance=rm=%.3f:bm=%.3f:rh=%.3f:bh=%.3f", rs, bs, rs*0.6, bs*0.6))
	}

	// Sharpness via unsharp mask.
	if adj.Sharpness > 0.02 {
		amount := clampVal(adj.Sharpness*0.8, 0.0, 1.6)
		filters = append(filters, fmt.Sprintf("unsharp=5:5:%.2f:5:5:0.0", amount))
	}

	// Color LUT presets.
	if lutFilter := buildLUTFilter(fx.ColorLUT); lutFilter != "" {
		filters = append(filters, lutFilter)
	}

	// Vignette.
	if adj.Vignette > 0.01 {
		angle := clampVal(adj.Vignette*0.65, 0.0, 0.85)
		filters = append(filters, fmt.Sprintf("vignette=angle=%.3f", angle))
	}

	// Film grain.
	if fx.FilmGrain > 0.01 {
		strength := int(fx.FilmGrain * 28.0)
		if strength < 1 {
			strength = 1
		}
		filters = append(filters, fmt.Sprintf("noise=alls=%d:allf=t+u", strength))
	}

	filters = append(filters, "format=yuv420p")
	chains = append(chains, fmt.Sprintf("[%s]%s[out_v4l2]", currentPad, strings.Join(filters, ",")))
	chains = append(chains, "[prev_raw]scale=960:-2:flags=fast_bilinear,format=yuvj420p[out_preview]")

	return extraInputs, strings.Join(chains, ";")
}

// BuildAndroidPlan builds an FFmpeg pipeline reading raw Annex-B h264 or hevc frames from stdin.
func BuildAndroidPlan(cfg config.Config, st state.CameraState, aiStage BackgroundStage, writeV4L2 bool, codec string) PipelinePlan {
	if codec != "hevc" {
		codec = "h264"
	}
	plan := PipelinePlan{
		Mode: state.ModeAndroid,
	}
	extraInputs, filterGraph := BuildFilterGraph(st, aiStage, writeV4L2)
	plan.FilterGraph = filterGraph

	ffmpegArgs := []string{
		"-hide_banner", "-loglevel", "warning",
		"-threads", "0",
		"-fflags", "nobuffer",
		"-flags", "low_delay",
		"-probesize", "32",
		"-analyzeduration", "0",
		"-avioflags", "direct",
	}
	if SupportsCUDA(cfg.FFmpegBin) {
		ffmpegArgs = append(ffmpegArgs, "-hwaccel", "cuda")
	}
	ffmpegArgs = append(ffmpegArgs,
		"-framerate", fmt.Sprintf("%d", minInt(st.Telemetry.TargetFPS, 30)),
		"-f", codec, "-i", "pipe:0",
	)
	ffmpegArgs = append(ffmpegArgs, extraInputs...)
	ffmpegArgs = append(ffmpegArgs, "-filter_complex", filterGraph)
	ffmpegArgs = appendFFmpegOutputs(ffmpegArgs, writeV4L2, st.Connection.V4L2Device)
	plan.Filter = CommandSpec{
		Binary: cfg.FFmpegBin,
		Args:   ffmpegArgs,
		Shell:  formatShell(cfg.FFmpegBin, ffmpegArgs),
	}
	return plan
}

// BuildPipelinePlan builds the exact commands for the current camera state and environment.
func BuildPipelinePlan(cfg config.Config, st state.CameraState, aiStage BackgroundStage, writeV4L2 bool) PipelinePlan {
	plan := PipelinePlan{
		Mode: st.Connection.Mode,
	}

	var inputArgs []string
	switch st.Connection.Mode {
	case state.ModeUSB:
		plan.PreCommands = append(plan.PreCommands, BuildADBDevicesCommand(cfg.ADBBin))
		scrcpy := BuildScrcpyCommand(cfg.ScrcpyBin, st, false)
		plan.Ingest = &scrcpy
		plan.V4L2SinkIngest = true
		writeV4L2 = false
		inputArgs = []string{"-fflags", "nobuffer", "-flags", "low_delay", "-f", "v4l2", "-i", st.Connection.V4L2Device}
	case state.ModeWiFi:
		if st.Connection.USBSerial == "" && st.Connection.WiFiIP != "" {
			plan.PreCommands = append(plan.PreCommands, BuildADBConnectCommand(cfg.ADBBin, st.Connection.WiFiIP, st.Connection.WiFiPort))
		}
		scrcpy := BuildScrcpyCommand(cfg.ScrcpyBin, st, false)
		plan.Ingest = &scrcpy
		plan.V4L2SinkIngest = true
		writeV4L2 = false
		inputArgs = []string{"-fflags", "nobuffer", "-flags", "low_delay", "-f", "v4l2", "-i", st.Connection.V4L2Device}
	case state.ModeRTSP:
		inputArgs = []string{
			"-rtsp_transport", "tcp",
			"-fflags", "nobuffer",
			"-flags", "low_delay",
			"-analyzeduration", "500000",
			"-probesize", "500000",
			"-i", st.Connection.StreamURL,
		}
	case state.ModeSRT:
		inputArgs = []string{
			"-fflags", "nobuffer",
			"-flags", "low_delay",
			"-i", st.Connection.StreamURL,
		}
	case state.ModeAndroid:
		inputArgs = []string{
			"-fflags", "nobuffer",
			"-flags", "low_delay",
			"-probesize", "32",
			"-analyzeduration", "0",
			"-avioflags", "direct",
		}
		if SupportsCUDA(cfg.FFmpegBin) {
			inputArgs = append(inputArgs, "-hwaccel", "cuda")
		}
		inputArgs = append(inputArgs,
			"-framerate", fmt.Sprintf("%d", minInt(st.Telemetry.TargetFPS, 30)),
			"-f", "h264",
			"-i", "pipe:0",
		)
	default: // ModeDemo
		inputArgs = []string{
			"-re",
			"-f", "lavfi",
			"-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", st.Telemetry.Width, st.Telemetry.Height, minInt(st.Telemetry.TargetFPS, 30)),
		}
	}

	extraInputs, filterGraph := BuildFilterGraph(st, aiStage, writeV4L2)
	plan.FilterGraph = filterGraph

	ffmpegArgs := append([]string{"-hide_banner", "-loglevel", "warning", "-threads", "0"}, inputArgs...)
	ffmpegArgs = append(ffmpegArgs, extraInputs...)
	ffmpegArgs = append(ffmpegArgs, "-filter_complex", filterGraph)
	ffmpegArgs = appendFFmpegOutputs(ffmpegArgs, writeV4L2, st.Connection.V4L2Device)

	plan.Filter = CommandSpec{
		Binary: cfg.FFmpegBin,
		Args:   ffmpegArgs,
		Shell:  formatShell(cfg.FFmpegBin, ffmpegArgs),
	}
	return plan
}

func appendFFmpegOutputs(args []string, writeV4L2 bool, v4l2Device string) []string {
	if writeV4L2 {
		args = append(args,
			"-map", "[out_v4l2]",
			"-f", "v4l2",
			"-pix_fmt", "yuv420p",
			"-flush_packets", "1",
			v4l2Device,
		)
	}

	// Low-latency MJPEG preview stream written to stdout pipe for the Go web server.
	return append(args,
		"-map", "[out_preview]",
		"-strict", "unofficial",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-q:v", "5",
		"-flush_packets", "1",
		"pipe:1",
	)
}

func buildLUTFilter(lut state.ColorLUT) string {
	switch lut {
	case state.LUTCinematic:
		return "colorbalance=rs=-0.05:gs=0.01:bs=0.08:rh=0.07:gh=0.02:bh=-0.06,eq=contrast=1.08:saturation=0.92"
	case state.LUTWarmFilm:
		return "colorbalance=rs=0.06:gs=0.02:bs=-0.05:rm=0.05:bm=-0.04,eq=contrast=1.04:saturation=1.06"
	case state.LUTCoolTeal:
		return "colorbalance=rs=-0.08:gs=0.04:bs=0.10:rm=-0.04:bm=0.06,eq=contrast=1.06:saturation=0.95"
	case state.LUTBWNoir:
		return "hue=s=0,eq=contrast=1.22:brightness=-0.03"
	case state.LUTVivid:
		return "eq=contrast=1.10:saturation=1.32"
	default:
		return ""
	}
}

func formatShell(bin string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, quoteArg(bin))
	for _, a := range args {
		parts = append(parts, quoteArg(a))
	}
	return strings.Join(parts, " ")
}

func quoteArg(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n'\"\\;[](),$") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func clampVal(v, min, max float64) float64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
