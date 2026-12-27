package pipeline

import (
	"fmt"
	"strings"

	"phonecam/internal/config"
	"phonecam/internal/state"
)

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
// 1. Optional modular AI background stage
// 2. Real-time image adjustments (exposure, brightness, contrast, saturation, white balance, zoom, sharpness, vignette)
// 3. Effects (color LUT presets, film grain, mirror)
// 4. Dual output split: full native quality to v4l2loopback and low-latency MJPEG stream to the web UI.
func BuildFilterGraph(st state.CameraState, aiStage BackgroundStage, writeV4L2 bool) (extraInputs []string, graph string) {
	w := st.Telemetry.Width
	h := st.Telemetry.Height
	fps := st.Telemetry.TargetFPS
	adj := st.Adjustments
	fx := st.Effects

	var chains []string
	currentPad := "0:v"

	// Stage 1: Modular AI Background Removal / Blur / Replacement.
	if aiStage != nil {
		inputs, aiFilter, active := aiStage.FilterGraph(currentPad, "bg_out", st.Background, w, h)
		if active && aiFilter != "" {
			extraInputs = append(extraInputs, inputs...)
			chains = append(chains, aiFilter)
			currentPad = "bg_out"
		}
	}

	// Stage 2: Image adjustments & effects filter chain on native stream.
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
	// Combine exposure (-1..1) as subtle brightness/gamma adjustment with eq.
	combinedBrightness := clampVal(adj.Brightness+adj.Exposure*0.22, -1.0, 1.0)
	gamma := clampVal(1.0+adj.Exposure*0.45, 0.4, 2.2)
	if combinedBrightness != 0 || adj.Contrast != 1.0 || adj.Saturation != 1.0 || gamma != 1.0 {
		filters = append(filters, fmt.Sprintf(
			"eq=brightness=%.3f:contrast=%.3f:saturation=%.3f:gamma=%.3f",
			combinedBrightness, adj.Contrast, adj.Saturation, gamma,
		))
	}

	// White balance approximation relative to 5600K daylight neutral.
	if adj.WhiteBalance != 5600 {
		shift := float64(adj.WhiteBalance-5600) / 3000.0 // ~[-1.03, +0.96]
		rs := clampVal(shift*0.18, -0.35, 0.35)
		bs := clampVal(-shift*0.18, -0.35, 0.35)
		filters = append(filters, fmt.Sprintf("colorbalance=rm=%.3f:bm=%.3f:rh=%.3f:bh=%.3f", rs, bs, rs*0.6, bs*0.6))
	}

	// Sharpness via unsharp mask.
	if adj.Sharpness > 0.02 {
		amount := clampVal(adj.Sharpness*0.8, 0.0, 1.6)
		filters = append(filters, fmt.Sprintf("unsharp=5:5:%.2f:5:5:0.0", amount))
	}

	// Color LUT presets (implemented with built-in FFmpeg grading filters so no external .cube files are required).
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

	filters = append(filters, fmt.Sprintf("fps=%d", fps))

	procChain := fmt.Sprintf("[%s]%s[proc]", currentPad, strings.Join(filters, ","))
	chains = append(chains, procChain)

	// Stage 3: Split native output vs low-latency preview output.
	previewFPS := fps
	if previewFPS > 30 {
		previewFPS = 30
	}
	if writeV4L2 {
		chains = append(chains, fmt.Sprintf(
			"[proc]split=2[v4l2_raw][prev_raw];[v4l2_raw]format=yuv420p[out_v4l2];[prev_raw]scale=960:-2:flags=fast_bilinear,fps=%d,format=yuvj420p[out_preview]",
			previewFPS,
		))
	} else {
		chains = append(chains, fmt.Sprintf(
			"[proc]scale=960:-2:flags=fast_bilinear,fps=%d,format=yuvj420p[out_preview]",
			previewFPS,
		))
	}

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
		"-flags", "low_delay",
		"-probesize", "65536",
		"-analyzeduration", "200000",
		"-framerate", fmt.Sprintf("%d", minInt(st.Telemetry.TargetFPS, 30)),
		"-f", codec, "-i", "pipe:0",
	}
	ffmpegArgs = append(ffmpegArgs, extraInputs...)
	ffmpegArgs = append(ffmpegArgs, "-filter_complex", filterGraph)
	if writeV4L2 {
		ffmpegArgs = append(ffmpegArgs,
			"-map", "[out_v4l2]",
			"-f", "v4l2",
			"-pix_fmt", "yuv420p",
			st.Connection.V4L2Device,
		)
	}
	ffmpegArgs = append(ffmpegArgs,
		"-map", "[out_preview]",
		"-strict", "unofficial",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-q:v", "5",
		"pipe:1",
	)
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
			"-flags", "low_delay",
			"-probesize", "65536",
			"-analyzeduration", "200000",
			"-framerate", fmt.Sprintf("%d", minInt(st.Telemetry.TargetFPS, 30)),
			"-f", "h264",
			"-i", "pipe:0",
		}
	default: // ModeDemo
		inputArgs = []string{
			"-re",
			"-f", "lavfi",
			"-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", st.Telemetry.Width, st.Telemetry.Height, minInt(st.Telemetry.TargetFPS, 30)),
		}
	}

	extraInputs, filterGraph := BuildFilterGraph(st, aiStage, writeV4L2)
	plan.FilterGraph = filterGraph

	ffmpegArgs := append([]string{"-hide_banner", "-loglevel", "warning"}, inputArgs...)
	ffmpegArgs = append(ffmpegArgs, extraInputs...)
	ffmpegArgs = append(ffmpegArgs, "-filter_complex", filterGraph)

	if writeV4L2 {
		ffmpegArgs = append(ffmpegArgs,
			"-map", "[out_v4l2]",
			"-f", "v4l2",
			"-pix_fmt", "yuv420p",
			st.Connection.V4L2Device,
		)
	}

	// Low-latency MJPEG preview stream written to stdout pipe for the Go web server.
	ffmpegArgs = append(ffmpegArgs,
		"-map", "[out_preview]",
		"-strict", "unofficial",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-q:v", "5",
		"pipe:1",
	)

	plan.Filter = CommandSpec{
		Binary: cfg.FFmpegBin,
		Args:   ffmpegArgs,
		Shell:  formatShell(cfg.FFmpegBin, ffmpegArgs),
	}
	return plan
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
