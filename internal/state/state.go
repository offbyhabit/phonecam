package state

import (
	"fmt"
	"sync"
	"time"
)

// ConnectionMode represents how the smartphone stream is ingested.
type ConnectionMode string

const (
	ModeUSB     ConnectionMode = "usb"
	ModeWiFi    ConnectionMode = "wifi"
	ModeRTSP    ConnectionMode = "rtsp"
	ModeSRT     ConnectionMode = "srt"
	ModeAndroid ConnectionMode = "android"
	ModeDemo    ConnectionMode = "demo"
)

// SourceStatus represents the runtime state of the ingest/v4l2 pipeline.
type SourceStatus string

const (
	StatusIdle         SourceStatus = "idle"
	StatusConnecting   SourceStatus = "connecting"
	StatusStreaming    SourceStatus = "streaming"
	StatusDisconnected SourceStatus = "disconnected"
	StatusError        SourceStatus = "error"
)

// ColorLUT defines built-in color grading presets.
type ColorLUT string

const (
	LUTNone      ColorLUT = "none"
	LUTCinematic ColorLUT = "cinematic"
	LUTWarmFilm  ColorLUT = "warm_film"
	LUTCoolTeal  ColorLUT = "cool_teal"
	LUTBWNoir    ColorLUT = "bw_noir"
	LUTVivid     ColorLUT = "vivid"
)

// BackgroundMode defines the modular AI background stage preset.
type BackgroundMode string

const (
	BGNone        BackgroundMode = "none"
	BGSoftBlur    BackgroundMode = "soft_blur"
	BGHeavyBlur   BackgroundMode = "heavy_blur"
	BGCustomImage BackgroundMode = "custom_image"
)

// ConnectionSettings configures phone connectivity and ingest source.
type ConnectionSettings struct {
	Mode         ConnectionMode `json:"mode"`
	WiFiIP       string         `json:"wifiIp"`
	WiFiPort     int            `json:"wifiPort"`
	USBSerial    string         `json:"usbSerial"`
	StreamURL    string         `json:"streamUrl"`
	CameraFacing string         `json:"cameraFacing"` // "back" or "front"
	V4L2Device   string         `json:"v4l2Device"`
}

// ImageAdjustments holds real-time image processing parameters.
type ImageAdjustments struct {
	Exposure     float64 `json:"exposure"`     // -1.0 .. 1.0
	Brightness   float64 `json:"brightness"`   // -1.0 .. 1.0
	Contrast     float64 `json:"contrast"`     // 0.5 .. 2.0
	Saturation   float64 `json:"saturation"`   // 0.0 .. 2.0
	Zoom         float64 `json:"zoom"`         // 1.0 .. 3.0
	WhiteBalance int     `json:"whiteBalance"` // 2500 .. 8500 Kelvin
	Sharpness    float64 `json:"sharpness"`    // 0.0 .. 2.0
	Vignette     float64 `json:"vignette"`     // 0.0 .. 1.0
}

// EffectSettings holds stylized look settings.
type EffectSettings struct {
	ColorLUT  ColorLUT `json:"colorLut"`
	FilmGrain float64  `json:"filmGrain"` // 0.0 .. 1.0
	Rotation  int      `json:"rotation"`  // 0, 90, 180, 270
	FlipH     bool     `json:"flipH"`
}

// BackgroundSettings configures the backend AI segmentation/background stage.
type BackgroundSettings struct {
	Mode        BackgroundMode `json:"mode"`
	CustomImage string         `json:"customImage"`
	Backend     string         `json:"backend"` // "ffmpeg-filter" | "gstreamer" | "onnx-worker"
}

// PhoneTelemetry captures live hardware stats sent by the Android companion app.
type PhoneTelemetry struct {
	Connected      bool    `json:"connected"`
	Streaming      bool    `json:"streaming"`
	BatteryPercent int     `json:"batteryPercent"`
	ThermalStatus  string  `json:"thermalStatus,omitempty"`
	ActiveLens     string  `json:"activeLens,omitempty"`
	ActualFPS      float64 `json:"actualFps"`
	BitrateMbps    float64 `json:"bitrateMbps"`
}

// Telemetry holds live stream health and device stats.
type Telemetry struct {
	Status           SourceStatus   `json:"status"`
	Width            int            `json:"width"`
	Height           int            `json:"height"`
	FPS              float64        `json:"fps"`
	TargetFPS        int            `json:"targetFps"`
	BitrateKbps      int            `json:"bitrateKbps"`
	LatencyMs        int            `json:"latencyMs"`
	UptimeSec        int64          `json:"uptimeSec"`
	V4L2LoopbackOK   bool           `json:"v4l2LoopbackOk"`
	V4L2LoopbackInfo string         `json:"v4l2LoopbackInfo"`
	ScrcpyAvailable  bool           `json:"scrcpyAvailable"`
	ADBAvailable     bool           `json:"adbAvailable"`
	FFmpegAvailable  bool           `json:"ffmpegAvailable"`
	Phone            PhoneTelemetry `json:"phone"`
	LastError        string         `json:"lastError,omitempty"`
	StartedAt        time.Time      `json:"-"`
}

// CameraState is the complete snapshot serialized to UI clients over WebSocket and REST.
type CameraState struct {
	Connection  ConnectionSettings `json:"connection"`
	Adjustments ImageAdjustments   `json:"adjustments"`
	Effects     EffectSettings     `json:"effects"`
	Background  BackgroundSettings `json:"background"`
	Telemetry   Telemetry          `json:"telemetry"`
	Revision    uint64             `json:"revision"`
}

// Store is a concurrency-safe container for CameraState.
type Store struct {
	mu        sync.RWMutex
	state     CameraState
	listeners []chan CameraState
}

// NewStore initializes a Store with default camera parameters.
func NewStore(v4l2Device string, width, height, fps, bitrateKbps int, demo bool) *Store {
	mode := ModeUSB
	if demo {
		mode = ModeDemo
	}
	return &Store{
		state: CameraState{
			Connection: ConnectionSettings{
				Mode:         mode,
				WiFiIP:       "192.168.1.100",
				WiFiPort:     5555,
				StreamURL:    "rtsp://192.168.1.100:8554/live",
				CameraFacing: "back",
				V4L2Device:   v4l2Device,
			},
			Adjustments: DefaultAdjustments(),
			Effects: EffectSettings{
				ColorLUT:  LUTNone,
				FilmGrain: 0.0,
				Rotation:  0,
				FlipH:     false,
			},
			Background: BackgroundSettings{
				Mode:        BGNone,
				CustomImage: "studio-gradient",
				Backend:     "ffmpeg-filter",
			},
			Telemetry: Telemetry{
				Status:      StatusIdle,
				Width:       width,
				Height:      height,
				TargetFPS:   fps,
				BitrateKbps: bitrateKbps,
			},
			Revision: 1,
		},
	}
}

// DefaultAdjustments returns neutral image adjustment values.
func DefaultAdjustments() ImageAdjustments {
	return ImageAdjustments{
		Exposure:     0.0,
		Brightness:   0.0,
		Contrast:     1.0,
		Saturation:   1.0,
		Zoom:         1.0,
		WhiteBalance: 5600,
		Sharpness:    0.35,
		Vignette:     0.0,
	}
}

// Snapshot returns a copy of the current state.
func (s *Store) Snapshot() CameraState {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.state
	if !cp.Telemetry.StartedAt.IsZero() && cp.Telemetry.Status == StatusStreaming {
		cp.Telemetry.UptimeSec = int64(time.Since(cp.Telemetry.StartedAt).Seconds())
	}
	return cp
}

// Subscribe registers a listener channel for state updates.
func (s *Store) Subscribe() chan CameraState {
	ch := make(chan CameraState, 16)
	s.mu.Lock()
	s.listeners = append(s.listeners, ch)
	s.mu.Unlock()
	return ch
}

// Unsubscribe removes a listener channel.
func (s *Store) Unsubscribe(ch chan CameraState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, l := range s.listeners {
		if l == ch {
			s.listeners = append(s.listeners[:i], s.listeners[i+1:]...)
			close(ch)
			return
		}
	}
}

// Update mutates the state under lock, clamps values, bumps Revision, and notifies subscribers.
func (s *Store) Update(fn func(st *CameraState)) CameraState {
	s.mu.Lock()
	fn(&s.state)
	sanitize(&s.state)
	s.state.Revision++
	snap := s.state
	if !snap.Telemetry.StartedAt.IsZero() && snap.Telemetry.Status == StatusStreaming {
		snap.Telemetry.UptimeSec = int64(time.Since(snap.Telemetry.StartedAt).Seconds())
	}
	listeners := append([]chan CameraState(nil), s.listeners...)
	s.mu.Unlock()

	for _, ch := range listeners {
		select {
		case ch <- snap:
		default:
			// Drop slow consumer update to keep control path non-blocking.
		}
	}
	return snap
}

func sanitize(st *CameraState) {
	st.Adjustments.Exposure = clamp(st.Adjustments.Exposure, -1.0, 1.0)
	st.Adjustments.Brightness = clamp(st.Adjustments.Brightness, -1.0, 1.0)
	st.Adjustments.Contrast = clamp(st.Adjustments.Contrast, 0.5, 2.0)
	st.Adjustments.Saturation = clamp(st.Adjustments.Saturation, 0.0, 2.0)
	st.Adjustments.Zoom = clamp(st.Adjustments.Zoom, 1.0, 3.0)
	if st.Adjustments.WhiteBalance < 2500 {
		st.Adjustments.WhiteBalance = 2500
	} else if st.Adjustments.WhiteBalance > 8500 {
		st.Adjustments.WhiteBalance = 8500
	}
	st.Adjustments.Sharpness = clamp(st.Adjustments.Sharpness, 0.0, 2.0)
	st.Adjustments.Vignette = clamp(st.Adjustments.Vignette, 0.0, 1.0)
	st.Effects.FilmGrain = clamp(st.Effects.FilmGrain, 0.0, 1.0)
	switch st.Effects.Rotation {
	case 0, 90, 180, 270:
	default:
		st.Effects.Rotation = 0
	}

	if st.Connection.WiFiPort <= 0 || st.Connection.WiFiPort > 65535 {
		st.Connection.WiFiPort = 5555
	}
	if st.Connection.CameraFacing != "front" && st.Connection.CameraFacing != "back" {
		st.Connection.CameraFacing = "back"
	}
	if st.Telemetry.Width <= 0 {
		st.Telemetry.Width = 1920
	}
	if st.Telemetry.Height <= 0 {
		st.Telemetry.Height = 1080
	}
	if st.Telemetry.TargetFPS <= 0 {
		st.Telemetry.TargetFPS = 60
	}
	if st.Telemetry.BitrateKbps <= 0 {
		st.Telemetry.BitrateKbps = 16000
	}
}

func clamp(v, min, max float64) float64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

// ValidateConnection checks whether the current connection settings have required fields.
func (c ConnectionSettings) Validate() error {
	switch c.Mode {
	case ModeUSB, ModeWiFi, ModeAndroid, ModeDemo:
		return nil
	case ModeRTSP, ModeSRT:
		if c.StreamURL == "" {
			return fmt.Errorf("streamUrl is required in %s mode", c.Mode)
		}
		return nil
	default:
		return fmt.Errorf("unsupported connection mode: %q", c.Mode)
	}
}
