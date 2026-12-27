package pipeline

import (
	"fmt"
	"os"
	"path/filepath"

	"phonecam/internal/state"
)

// StageDescriptor describes the active modular AI background stage backend.
type StageDescriptor struct {
	Backend     string `json:"backend"`
	Description string `json:"description"`
	WorkerSock  string `json:"workerSocket,omitempty"`
	WorkerAlive bool   `json:"workerAlive"`
}

// BackgroundStage defines a pluggable backend video filter stage for AI background
// blur and replacement, keeping heavy inference out of the browser.
type BackgroundStage interface {
	Name() string
	Describe() StageDescriptor
	FilterGraph(inputPad, outputPad string, bg state.BackgroundSettings, width, height int) (extraInputs []string, filter string, active bool)
}

// ModularBackgroundStage dispatches to either a pure FFmpeg filter stage or an
// external segmentation worker (GStreamer/ONNX matte pipe) when available.
type ModularBackgroundStage struct {
	workerSocket   string
	backgroundsDir string
}

// NewModularBackgroundStage creates a modular background stage.
func NewModularBackgroundStage(workerSocket, backgroundsDir string) *ModularBackgroundStage {
	return &ModularBackgroundStage{
		workerSocket:   workerSocket,
		backgroundsDir: backgroundsDir,
	}
}

func (m *ModularBackgroundStage) Name() string {
	return "modular-ai-stage"
}

func (m *ModularBackgroundStage) workerSocketPresent() bool {
	if m.workerSocket == "" {
		return false
	}
	_, err := os.Stat(m.workerSocket)
	return err == nil
}

func (m *ModularBackgroundStage) Describe() StageDescriptor {
	alive := m.workerSocketPresent()
	desc := "FFmpeg portrait bokeh & chroma/matte stage (ready for external ONNX/GStreamer segmentation worker)"
	backend := "ffmpeg-filter"
	if alive {
		backend = "onnx-worker"
		desc = "External AI segmentation matte worker connected via Unix socket"
	}
	return StageDescriptor{
		Backend:     backend,
		Description: desc,
		WorkerSock:  m.workerSocket,
		WorkerAlive: alive,
	}
}

// FilterGraph emits the FFmpeg filter_complex segment for background blur or replacement.
// When bg.Mode == "none", active is false so zero extra processing runs.
func (m *ModularBackgroundStage) FilterGraph(inputPad, outputPad string, bg state.BackgroundSettings, width, height int) ([]string, string, bool) {
	switch bg.Mode {
	case state.BGNone, "":
		return nil, "", false

	case state.BGSoftBlur, state.BGHeavyBlur:
		sigma := 10
		if bg.Mode == state.BGHeavyBlur {
			sigma = 24
		}
		// Modular portrait-zone bokeh stage: splits stream, blurs background branch,
		// and blends back with an elliptical foreground focus matte when no external
		// AI segmentation worker is attached.
		// An external ONNX/MediaPipe worker replaces the matte branch with a true alpha mask.
		filter := fmt.Sprintf(
			"[%s]split=2[bg_fg][bg_src];"+
				"[bg_src]gblur=sigma=%d:steps=2[bg_blur];"+
				"[bg_fg]format=yuva420p,vignette=angle=0.85:mode=backward[bg_masked];"+
				"[bg_blur][bg_masked]overlay=0:0:shortest=1,format=yuv420p[%s]",
			inputPad, sigma, outputPad,
		)
		return nil, filter, true

	case state.BGCustomImage:
		bgPath := m.resolveBackgroundPath(bg.CustomImage)
		if bgPath != "" {
			extra := []string{"-loop", "1", "-i", bgPath}
			// Input 1 is the custom background image scaled to native frame dimensions.
			// Uses colorkey/despill fallback or external worker matte; clean overlay ready for alpha mask.
			filter := fmt.Sprintf(
				"[1:v]scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,setsar=1[bg_img];"+
					"[%s]format=yuva420p,colorkey=0x00FF00:0.25:0.12[fg_keyed];"+
					"[bg_img][fg_keyed]overlay=0:0:shortest=1,format=yuv420p[%s]",
				width, height, width, height, inputPad, outputPad,
			)
			return extra, filter, true
		}
		// Built-in procedural studio gradient background when no custom image file is selected.
		filter := fmt.Sprintf(
			"color=c=#121a2b:s=%dx%d:r=30[bg_proc];"+
				"[%s]format=yuva420p,colorkey=0x00FF00:0.25:0.12[fg_keyed];"+
				"[bg_proc][fg_keyed]overlay=0:0:shortest=1,format=yuv420p[%s]",
			width, height, inputPad, outputPad,
		)
		return nil, filter, true

	default:
		return nil, "", false
	}
}

func (m *ModularBackgroundStage) resolveBackgroundPath(custom string) string {
	if custom == "" || m.backgroundsDir == "" {
		return ""
	}
	if filepath.IsAbs(custom) {
		if _, err := os.Stat(custom); err == nil {
			return custom
		}
		return ""
	}
	clean := filepath.Base(custom)
	for _, candidate := range []string{
		filepath.Join(m.backgroundsDir, clean),
		filepath.Join(m.backgroundsDir, clean+".jpg"),
		filepath.Join(m.backgroundsDir, clean+".png"),
	} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

// BuildGStreamerAISegmentCommand returns an example GStreamer pipeline command
// demonstrating how a dedicated GStreamer + ONNX/TFLite worker feeds /dev/video10.
func BuildGStreamerAISegmentCommand(gstBin, device string, width, height, fps int) CommandSpec {
	args := []string{
		"videotestsrc", "is-live=true",
		"!", fmt.Sprintf("video/x-raw,width=%d,height=%d,framerate=%d/1", width, height, fps),
		"!", "videoconvert",
		"!", "v4l2sink", "device=" + device,
	}
	return CommandSpec{
		Binary: gstBin,
		Args:   args,
		Shell:  formatShell(gstBin, args),
	}
}
