package server

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"phonecam/internal/config"
	"phonecam/internal/discovery"
	"phonecam/internal/pipeline"
	"phonecam/internal/state"
	"phonecam/web"
)

func TestHTTPAndWSControlFlow(t *testing.T) {
	cfg := config.Default()
	store := state.NewStore("/dev/video10", 1920, 1080, 60, 16000, false)
	aiStage := pipeline.NewModularBackgroundStage(cfg.AIWorkerSocket, cfg.BackgroundsDir)
	preview := pipeline.NewPreviewHub()
	mgr := pipeline.NewManager(cfg, store, aiStage, preview)
	disc := discovery.NewService(9001, 8090, 9000)

	srv := New(t.Context(), cfg, store, mgr, preview, disc, web.Assets)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Check UI root serves HTML
	res, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET / failed: %v", err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(body), "PhoneCam") {
		t.Fatalf("expected index.html, got status=%d", res.StatusCode)
	}

	// Check /api/commands returns built commands
	cmdRes, err := http.Get(ts.URL + "/api/commands")
	if err != nil {
		t.Fatalf("GET /api/commands failed: %v", err)
	}
	var cmdPayload map[string]any
	_ = json.NewDecoder(cmdRes.Body).Decode(&cmdPayload)
	cmdRes.Body.Close()
	if cmdPayload["plan"] == nil || cmdPayload["v4l2SetupCmd"] == nil {
		t.Fatalf("expected plan and v4l2SetupCmd in /api/commands")
	}

	// Connect via WebSocket and dispatch control updates
	addr := strings.TrimPrefix(ts.URL, "http://")
	rawConn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial ws failed: %v", err)
	}
	defer rawConn.Close()

	req := "GET /ws HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	_, _ = rawConn.Write([]byte(req))
	br := bufio.NewReader(rawConn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("ws handshake failed: status=%v err=%v", resp, err)
	}

	// Read initial "init" message
	initRaw := readServerWSFrame(t, br)
	var initMsg ServerMessage
	if err := json.Unmarshal(initRaw, &initMsg); err != nil || initMsg.Type != "init" {
		t.Fatalf("expected init ws message, got %s", string(initRaw))
	}

	// Send set_adjustments + set_background + set_effects
	sendClientWSFrame(t, rawConn, `{"type":"set_adjustments","id":"1","payload":{"exposure":0.4,"whiteBalance":4800,"zoom":1.5}}`)
	sendClientWSFrame(t, rawConn, `{"type":"set_background","id":"2","payload":{"mode":"heavy_blur"}}`)
	sendClientWSFrame(t, rawConn, `{"type":"set_effects","id":"3","payload":{"rotation":90,"flipH":true}}`)

	// Fetch REST state to verify mutations persisted and clamped
	stRes, err := http.Get(ts.URL + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state failed: %v", err)
	}
	defer stRes.Body.Close()
	// Drain WS messages until ack id="3" arrives so all 3 mutations are guaranteed applied.
	for {
		raw := readServerWSFrame(t, br)
		var m ServerMessage
		if err := json.Unmarshal(raw, &m); err == nil && m.Type == "ack" && m.ID == "3" {
			break
		}
	}

	stRes2, err := http.Get(ts.URL + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state failed: %v", err)
	}
	defer stRes2.Body.Close()
	var st state.CameraState
	if err := json.NewDecoder(stRes2.Body).Decode(&st); err != nil {
		t.Fatalf("decode state failed: %v", err)
	}
	if st.Adjustments.Exposure != 0.4 || st.Adjustments.WhiteBalance != 4800 || st.Adjustments.Zoom != 1.5 {
		t.Fatalf("unexpected adjustments after WS update: %+v", st.Adjustments)
	}
	if st.Effects.Rotation != 90 || !st.Effects.FlipH {
		t.Fatalf("unexpected effects after WS update: %+v", st.Effects)
	}
}

func sendClientWSFrame(t *testing.T, w io.Writer, msg string) {
	t.Helper()
	payload := []byte(msg)
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	var hdr []byte
	if len(payload) < 126 {
		hdr = []byte{0x81, 0x80 | byte(len(payload))}
	} else {
		hdr = []byte{0x81, 0x80 | 126, byte(len(payload) >> 8), byte(len(payload))}
	}
	masked := make([]byte, len(payload))
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	_, _ = w.Write(hdr)
	_, _ = w.Write(mask[:])
	_, _ = w.Write(masked)
}

func readServerWSFrame(t *testing.T, br *bufio.Reader) []byte {
	t.Helper()
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		t.Fatalf("read ws header: %v", err)
	}
	length := int(hdr[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		_, _ = io.ReadFull(br, ext[:])
		length = int(ext[0])<<8 | int(ext[1])
	case 127:
		var ext [8]byte
		_, _ = io.ReadFull(br, ext[:])
		length = int(ext[6])<<8 | int(ext[7])
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatalf("read ws payload: %v", err)
	}
	return payload
}
