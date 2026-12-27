package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"phonecam/internal/config"
	"phonecam/internal/discovery"
	"phonecam/internal/pipeline"
	"phonecam/internal/state"
	"phonecam/internal/ws"
)

// ControlMessage is an inbound WebSocket command envelope from the web UI.
type ControlMessage struct {
	Type    string          `json:"type"`
	ID      string          `json:"id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// ServerMessage is an outbound WebSocket message pushed to connected UIs.
type ServerMessage struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	Data any    `json:"data,omitempty"`
	Err  string `json:"error,omitempty"`
}

// Server hosts the web UI, WebSocket control endpoint, REST inspection routes, and MJPEG preview.
type Server struct {
	cfg       config.Config
	store     *state.Store
	manager   *pipeline.Manager
	preview   *pipeline.PreviewHub
	discovery *discovery.Service
	webFS     fs.FS
	appCtx    context.Context

	clientsMu sync.Mutex
	clients   map[*ws.Conn]struct{}
}

// New creates a configured Server instance.
func New(appCtx context.Context, cfg config.Config, store *state.Store, manager *pipeline.Manager, preview *pipeline.PreviewHub, disc *discovery.Service, webFS fs.FS) *Server {
	s := &Server{
		cfg:       cfg,
		store:     store,
		manager:   manager,
		preview:   preview,
		discovery: disc,
		webFS:     webFS,
		appCtx:    appCtx,
		clients:   make(map[*ws.Conn]struct{}),
	}
	go s.broadcastLoop()
	if disc != nil {
		go s.discoveryBroadcastLoop()
	}
	return s
}

// Handler returns the HTTP mux for all routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/stream/preview.mjpg", s.handleMJPEGPreview)
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/probe", s.handleProbe)
	mux.HandleFunc("/api/commands", s.handleCommands)
	mux.HandleFunc("/api/backgrounds", s.handleBackgrounds)
	mux.HandleFunc("/api/discover", s.handleDiscover)

	fileServer := http.FileServer(http.FS(s.webFS))
	mux.Handle("/", fileServer)
	return mux
}

func (s *Server) discoveryBroadcastLoop() {
	sub := s.discovery.Subscribe()
	defer s.discovery.Unsubscribe(sub)

	for {
		select {
		case <-s.appCtx.Done():
			return
		case devices, ok := <-sub:
			if !ok {
				return
			}
			s.broadcast(ServerMessage{
				Type: "discovered_devices",
				Data: devices,
			})
		}
	}
}

func (s *Server) broadcastLoop() {
	sub := s.store.Subscribe()
	defer s.store.Unsubscribe(sub)

	for {
		select {
		case <-s.appCtx.Done():
			return
		case st, ok := <-sub:
			if !ok {
				return
			}
			s.broadcast(ServerMessage{
				Type: "state",
				Data: st,
			})
		}
	}
}

func (s *Server) broadcast(msg ServerMessage) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}

	s.clientsMu.Lock()
	conns := make([]*ws.Conn, 0, len(s.clients))
	for c := range s.clients {
		conns = append(conns, c)
	}
	s.clientsMu.Unlock()

	for _, c := range conns {
		if err := c.WriteText(raw); err != nil {
			s.removeClient(c)
		}
	}
}

func (s *Server) addClient(c *ws.Conn) {
	s.clientsMu.Lock()
	s.clients[c] = struct{}{}
	s.clientsMu.Unlock()
}

func (s *Server) removeClient(c *ws.Conn) {
	s.clientsMu.Lock()
	delete(s.clients, c)
	s.clientsMu.Unlock()
	_ = c.Close()
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := ws.Upgrade(w, r)
	if err != nil {
		http.Error(w, "websocket upgrade failed: "+err.Error(), http.StatusBadRequest)
		return
	}

	probe := s.manager.Probe(s.appCtx)
	plan := s.manager.InspectPlan(s.appCtx)

	// Push initial snapshot + system probe before subscribing to broadcasts
	// so "init" is guaranteed to be the first message the client receives.
	var discovered []discovery.DiscoveredDevice
	if s.discovery != nil {
		discovered = s.discovery.Devices()
	}
	_ = s.sendJSON(conn, ServerMessage{
		Type: "init",
		Data: map[string]any{
			"state":             s.store.Snapshot(),
			"probe":             probe,
			"plan":              plan,
			"discoveredDevices": discovered,
		},
	})

	s.addClient(conn)
	defer s.removeClient(conn)

	for {
		raw, err := conn.ReadText()
		if err != nil {
			if err != io.EOF {
				log.Printf("ws read error: %v", err)
			}
			return
		}

		var msg ControlMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			_ = s.sendJSON(conn, ServerMessage{Type: "error", Err: "invalid json message"})
			continue
		}
		s.dispatchWSCommand(conn, msg)
	}
}

func (s *Server) dispatchWSCommand(conn *ws.Conn, msg ControlMessage) {
	switch msg.Type {
	case "get_state":
		_ = s.sendJSON(conn, ServerMessage{
			Type: "init",
			ID:   msg.ID,
			Data: map[string]any{
				"state": s.store.Snapshot(),
				"probe": s.manager.Probe(s.appCtx),
				"plan":  s.manager.InspectPlan(s.appCtx),
			},
		})

	case "set_connection":
		var payload struct {
			Mode         *state.ConnectionMode `json:"mode"`
			WiFiIP       *string               `json:"wifiIp"`
			WiFiPort     *int                  `json:"wifiPort"`
			USBSerial    *string               `json:"usbSerial"`
			StreamURL    *string               `json:"streamUrl"`
			CameraFacing *string               `json:"cameraFacing"`
			V4L2Device   *string               `json:"v4l2Device"`
			AutoStart    bool                  `json:"autoStart"`
		}
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
			return
		}
		updated := s.store.Update(func(st *state.CameraState) {
			if payload.Mode != nil {
				st.Connection.Mode = *payload.Mode
			}
			if payload.WiFiIP != nil {
				st.Connection.WiFiIP = strings.TrimSpace(*payload.WiFiIP)
			}
			if payload.WiFiPort != nil {
				st.Connection.WiFiPort = *payload.WiFiPort
			}
			if payload.USBSerial != nil {
				st.Connection.USBSerial = strings.TrimSpace(*payload.USBSerial)
			}
			if payload.StreamURL != nil {
				st.Connection.StreamURL = strings.TrimSpace(*payload.StreamURL)
			}
			if payload.CameraFacing != nil {
				st.Connection.CameraFacing = *payload.CameraFacing
			}
			if payload.V4L2Device != nil && strings.TrimSpace(*payload.V4L2Device) != "" {
				st.Connection.V4L2Device = strings.TrimSpace(*payload.V4L2Device)
			}
		})

		if payload.AutoStart || updated.Telemetry.Status == state.StatusStreaming || updated.Telemetry.Status == state.StatusConnecting {
			if err := s.manager.Start(s.appCtx); err != nil {
				_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
				return
			}
		}
		_ = s.sendJSON(conn, ServerMessage{
			Type: "ack",
			ID:   msg.ID,
			Data: map[string]any{"plan": s.manager.InspectPlan(s.appCtx)},
		})

	case "set_adjustments":
		var patch map[string]any
		if err := json.Unmarshal(msg.Payload, &patch); err != nil {
			_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
			return
		}
		s.store.Update(func(st *state.CameraState) {
			if v, ok := numField(patch, "exposure"); ok {
				st.Adjustments.Exposure = v
			}
			if v, ok := numField(patch, "brightness"); ok {
				st.Adjustments.Brightness = v
			}
			if v, ok := numField(patch, "contrast"); ok {
				st.Adjustments.Contrast = v
			}
			if v, ok := numField(patch, "saturation"); ok {
				st.Adjustments.Saturation = v
			}
			if v, ok := numField(patch, "zoom"); ok {
				st.Adjustments.Zoom = v
			}
			if v, ok := numField(patch, "whiteBalance"); ok {
				st.Adjustments.WhiteBalance = int(v)
			}
			if v, ok := numField(patch, "sharpness"); ok {
				st.Adjustments.Sharpness = v
			}
			if v, ok := numField(patch, "vignette"); ok {
				st.Adjustments.Vignette = v
			}
		})
		s.manager.ScheduleRestart(s.appCtx, 250*time.Millisecond)
		_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID})

	case "set_effects":
		var payload struct {
			ColorLUT  *state.ColorLUT `json:"colorLut"`
			FilmGrain *float64        `json:"filmGrain"`
			Rotation  *int            `json:"rotation"`
			FlipH     *bool           `json:"flipH"`
			Mirror    *bool           `json:"mirror"`
		}
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
			return
		}
		s.store.Update(func(st *state.CameraState) {
			if payload.ColorLUT != nil {
				st.Effects.ColorLUT = *payload.ColorLUT
			}
			if payload.FilmGrain != nil {
				st.Effects.FilmGrain = *payload.FilmGrain
			}
			if payload.Rotation != nil {
				st.Effects.Rotation = *payload.Rotation
			}
			if payload.FlipH != nil {
				st.Effects.FlipH = *payload.FlipH
			} else if payload.Mirror != nil {
				st.Effects.FlipH = *payload.Mirror
			}
		})
		s.manager.ScheduleRestart(s.appCtx, 250*time.Millisecond)
		_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID})

	case "set_background":
		var payload struct {
			Mode        *state.BackgroundMode `json:"mode"`
			CustomImage *string               `json:"customImage"`
			Backend     *string               `json:"backend"`
		}
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
			return
		}
		s.store.Update(func(st *state.CameraState) {
			if payload.Mode != nil {
				st.Background.Mode = *payload.Mode
			}
			if payload.CustomImage != nil {
				st.Background.CustomImage = strings.TrimSpace(*payload.CustomImage)
			}
			if payload.Backend != nil && strings.TrimSpace(*payload.Backend) != "" {
				st.Background.Backend = strings.TrimSpace(*payload.Backend)
			}
		})
		s.manager.ScheduleRestart(s.appCtx, 250*time.Millisecond)
		_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID})

	case "pipeline_action":
		var payload struct {
			Action string `json:"action"`
		}
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
			return
		}
		switch payload.Action {
		case "start", "restart":
			if err := s.manager.Start(s.appCtx); err != nil {
				_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
				return
			}
		case "stop":
			s.manager.Stop()
		default:
			_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: "unknown action: " + payload.Action})
			return
		}
		_ = s.sendJSON(conn, ServerMessage{
			Type: "ack",
			ID:   msg.ID,
			Data: map[string]any{"plan": s.manager.InspectPlan(s.appCtx)},
		})

	case "probe_devices":
		_ = s.sendJSON(conn, ServerMessage{
			Type: "probe",
			ID:   msg.ID,
			Data: map[string]any{
				"probe": s.manager.Probe(s.appCtx),
				"plan":  s.manager.InspectPlan(s.appCtx),
			},
		})

	case "android_telemetry":
		var payload struct {
			BatteryPercent int     `json:"batteryPercent"`
			ThermalStatus  string  `json:"thermalStatus"`
			ActualFPS      float64 `json:"actualFps"`
			BitrateMbps    float64 `json:"bitrateMbps"`
			Width          int     `json:"width"`
			Height         int     `json:"height"`
			ActiveLens     string  `json:"activeLens"`
			Streaming      bool    `json:"streaming"`
		}
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
			return
		}
		s.store.Update(func(st *state.CameraState) {
			st.Telemetry.Phone = state.PhoneTelemetry{
				Connected:      true,
				Streaming:      payload.Streaming,
				BatteryPercent: payload.BatteryPercent,
				ThermalStatus:  payload.ThermalStatus,
				ActiveLens:     payload.ActiveLens,
				ActualFPS:      payload.ActualFPS,
				BitrateMbps:    payload.BitrateMbps,
			}
			if payload.Width > 0 && payload.Height > 0 {
				st.Telemetry.Width = payload.Width
				st.Telemetry.Height = payload.Height
			}
		})

	case "camera_control":
		var payload map[string]any
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: err.Error()})
			return
		}
		s.broadcast(ServerMessage{
			Type: "camera_control",
			Data: payload,
		})
		_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID})

	case "reset_defaults":
		s.store.Update(func(st *state.CameraState) {
			st.Adjustments = state.DefaultAdjustments()
			st.Effects = state.EffectSettings{ColorLUT: state.LUTNone, FilmGrain: 0, Rotation: 0, FlipH: false}
			st.Background.Mode = state.BGNone
		})
		s.manager.ScheduleRestart(s.appCtx, 120*time.Millisecond)
		_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID})

	default:
		_ = s.sendJSON(conn, ServerMessage{Type: "ack", ID: msg.ID, Err: "unknown command: " + msg.Type})
	}
}

func (s *Server) sendJSON(conn *ws.Conn, msg ServerMessage) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return conn.WriteText(raw)
}

func (s *Server) handleMJPEGPreview(w http.ResponseWriter, r *http.Request) {
	boundary := "phonecamframe"
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, _ := w.(http.Flusher)
	ch := s.preview.Subscribe()
	defer s.preview.Unsubscribe(ch)

	for {
		select {
		case <-r.Context().Done():
			return
		case frame, ok := <-ch:
			if !ok {
				return
			}
			header := fmt.Sprintf("--%s\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", boundary, len(frame))
			if _, err := w.Write([]byte(header)); err != nil {
				return
			}
			if _, err := w.Write(frame); err != nil {
				return
			}
			if _, err := w.Write([]byte("\r\n")); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"previewFrames": s.preview.FrameCount(),
	})
}

func (s *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Snapshot())
}

func (s *Server) handleProbe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.manager.Probe(r.Context()))
}

func (s *Server) handleCommands(w http.ResponseWriter, r *http.Request) {
	st := s.store.Snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"plan":         s.manager.InspectPlan(r.Context()),
		"v4l2SetupCmd": pipeline.BuildV4L2SetupCommand(st.Connection.V4L2Device),
		"adbTcpipCmd":  pipeline.BuildADBTCPIPCommand(s.cfg.ADBBin, st.Connection.USBSerial, st.Connection.WiFiPort),
		"gstExample":   pipeline.BuildGStreamerAISegmentCommand(s.cfg.GStreamerBin, st.Connection.V4L2Device, st.Telemetry.Width, st.Telemetry.Height, st.Telemetry.TargetFPS),
	})
}

func (s *Server) handleBackgrounds(w http.ResponseWriter, _ *http.Request) {
	presets := []map[string]string{
		{"id": "studio-gradient", "label": "Studio Slate (Built-in)"},
	}
	if entries, err := os.ReadDir(s.cfg.BackgroundsDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			ext := strings.ToLower(filepath.Ext(e.Name()))
			if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".webp" {
				presets = append(presets, map[string]string{
					"id":    e.Name(),
					"label": strings.TrimSuffix(e.Name(), ext),
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": presets})
}

func (s *Server) handleDiscover(w http.ResponseWriter, _ *http.Request) {
	if s.discovery == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"devices": []discovery.DiscoveredDevice{},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"host":    s.discovery.CurrentHostBeacon(),
		"devices": s.discovery.Devices(),
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func numField(m map[string]any, key string) (float64, bool) {
	raw, ok := m[key]
	if !ok {
		return 0, false
	}
	v, ok := raw.(float64)
	return v, ok
}
