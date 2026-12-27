package pipeline

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"phonecam/internal/config"
	"phonecam/internal/state"
)

// ProbeReport summarizes system tool and device availability.
type ProbeReport struct {
	V4L2        V4L2Status      `json:"v4l2"`
	ScrcpyFound bool            `json:"scrcpyFound"`
	ADBFound    bool            `json:"adbFound"`
	FFmpegFound bool            `json:"ffmpegFound"`
	ADBDevices  []string        `json:"adbDevices"`
	AIStage     StageDescriptor `json:"aiStage"`
}

// Manager coordinates ingest/filter subprocesses, telemetry, and live restarts.
type Manager struct {
	cfg     config.Config
	store   *state.Store
	aiStage BackgroundStage
	preview *PreviewHub

	mu         sync.Mutex
	cancelRun  context.CancelFunc
	runDone    chan struct{}
	restartSeq uint64
	debounceMu sync.Mutex
	debounce   *time.Timer
}

// NewManager creates a pipeline Manager.
func NewManager(cfg config.Config, store *state.Store, aiStage BackgroundStage, preview *PreviewHub) *Manager {
	return &Manager{
		cfg:     cfg,
		store:   store,
		aiStage: aiStage,
		preview: preview,
	}
}

// Probe checks installed binaries, v4l2loopback device, and connected ADB devices.
func (m *Manager) Probe(ctx context.Context) ProbeReport {
	st := m.store.Snapshot()
	v4l2 := InspectV4L2Device(ctx, m.cfg.V4L2CtlBin, st.Connection.V4L2Device)

	_, scrcpyErr := exec.LookPath(m.cfg.ScrcpyBin)
	_, adbErr := exec.LookPath(m.cfg.ADBBin)
	_, ffmpegErr := exec.LookPath(m.cfg.FFmpegBin)

	var adbDevices []string
	if adbErr == nil {
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		out, err := exec.CommandContext(probeCtx, m.cfg.ADBBin, "devices").CombinedOutput()
		cancel()
		if err == nil {
			for _, line := range strings.Split(string(out), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "List of devices") {
					continue
				}
				adbDevices = append(adbDevices, line)
			}
		}
	}

	m.store.Update(func(s *state.CameraState) {
		s.Telemetry.V4L2LoopbackOK = v4l2.Exists && v4l2.Writable
		s.Telemetry.V4L2LoopbackInfo = v4l2.Summary
		s.Telemetry.ScrcpyAvailable = scrcpyErr == nil
		s.Telemetry.ADBAvailable = adbErr == nil
		s.Telemetry.FFmpegAvailable = ffmpegErr == nil
	})

	return ProbeReport{
		V4L2:        v4l2,
		ScrcpyFound: scrcpyErr == nil,
		ADBFound:    adbErr == nil,
		FFmpegFound: ffmpegErr == nil,
		ADBDevices:  adbDevices,
		AIStage:     m.aiStage.Describe(),
	}
}

// InspectPlan returns the current PipelinePlan without launching subprocesses.
func (m *Manager) InspectPlan(ctx context.Context) PipelinePlan {
	st := m.store.Snapshot()
	v4l2 := InspectV4L2Device(ctx, m.cfg.V4L2CtlBin, st.Connection.V4L2Device)
	return BuildPipelinePlan(m.cfg, st, m.aiStage, v4l2.Exists && v4l2.Writable)
}

// Start launches the active camera pipeline in the background.
func (m *Manager) Start(parentCtx context.Context) error {
	m.Stop()

	st := m.store.Snapshot()
	if err := st.Connection.Validate(); err != nil {
		m.store.Update(func(s *state.CameraState) {
			s.Telemetry.Status = state.StatusError
			s.Telemetry.LastError = err.Error()
		})
		return err
	}

	report := m.Probe(parentCtx)
	if !report.FFmpegFound {
		err := fmt.Errorf("ffmpeg binary %q not found in PATH", m.cfg.FFmpegBin)
		m.store.Update(func(s *state.CameraState) {
			s.Telemetry.Status = state.StatusError
			s.Telemetry.LastError = err.Error()
		})
		return err
	}

	if (st.Connection.Mode == state.ModeUSB || st.Connection.Mode == state.ModeWiFi) && !report.ScrcpyFound {
		err := fmt.Errorf("scrcpy binary %q not found in PATH; install scrcpy or switch to RTSP/SRT/Demo mode", m.cfg.ScrcpyBin)
		m.store.Update(func(s *state.CameraState) {
			s.Telemetry.Status = state.StatusError
			s.Telemetry.LastError = err.Error()
		})
		return err
	}

	writeV4L2 := report.V4L2.Exists && report.V4L2.Writable
	resolvedState := m.resolveWiFiTarget(parentCtx, st, report.ADBDevices)
	plan := BuildPipelinePlan(m.cfg, resolvedState, m.aiStage, writeV4L2)

	ctx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})

	m.mu.Lock()
	m.cancelRun = cancel
	m.runDone = done
	m.mu.Unlock()

	m.store.Update(func(s *state.CameraState) {
		s.Telemetry.Status = state.StatusConnecting
		s.Telemetry.LastError = ""
		s.Telemetry.StartedAt = time.Now()
		s.Telemetry.UptimeSec = 0
	})

	go m.runLoop(ctx, done, plan)
	return nil
}

// ScheduleRestart debounces pipeline restarts when UI sliders move rapidly.
func (m *Manager) ScheduleRestart(parentCtx context.Context, delay time.Duration) {
	st := m.store.Snapshot()
	if st.Telemetry.Status != state.StatusStreaming && st.Telemetry.Status != state.StatusConnecting {
		return
	}

	m.debounceMu.Lock()
	defer m.debounceMu.Unlock()
	if m.debounce != nil {
		m.debounce.Stop()
	}
	seq := atomic.AddUint64(&m.restartSeq, 1)
	m.debounce = time.AfterFunc(delay, func() {
		if atomic.LoadUint64(&m.restartSeq) != seq {
			return
		}
		if err := m.Start(parentCtx); err != nil {
			log.Printf("pipeline restart error: %v", err)
		}
	})
}

// Stop terminates any running ingest or filter processes.
func (m *Manager) Stop() {
	m.mu.Lock()
	cancel := m.cancelRun
	done := m.runDone
	m.cancelRun = nil
	m.runDone = nil
	m.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}

	m.store.Update(func(s *state.CameraState) {
		if s.Telemetry.Status != state.StatusError {
			s.Telemetry.Status = state.StatusIdle
		}
		s.Telemetry.FPS = 0
		s.Telemetry.UptimeSec = 0
	})
}

func (m *Manager) runLoop(ctx context.Context, done chan struct{}, plan PipelinePlan) {
	defer close(done)

	// Run pre-commands (e.g. adb connect for WiFi mode).
	for _, pre := range plan.PreCommands {
		if pre.Binary == m.cfg.ADBBin {
			if _, err := exec.LookPath(pre.Binary); err != nil {
				continue
			}
		}
		preCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, err := exec.CommandContext(preCtx, pre.Binary, pre.Args...).CombinedOutput()
		cancel()
		if err != nil {
			log.Printf("pre-command %s failed: %v (%s)", pre.Shell, err, strings.TrimSpace(string(out)))
		}
	}

	var ingestCmd *exec.Cmd
	var ffmpegCmd *exec.Cmd

	runCtx, cancelRunCtx := context.WithCancel(ctx)
	defer cancelRunCtx()

	ffmpegCmd = exec.CommandContext(runCtx, plan.Filter.Binary, plan.Filter.Args...)

	var tcpIngestPipe io.WriteCloser
	var lastScrcpyErrMu sync.Mutex
	var lastScrcpyErr string
	sinkReady := make(chan struct{})
	var sinkOnce sync.Once
	ingestDone := make(chan error, 1)

	startScrcpy := func(piped bool) bool {
		ingestCmd = exec.CommandContext(runCtx, plan.Ingest.Binary, plan.Ingest.Args...)
		if piped {
			ingestOut, err := ingestCmd.StdoutPipe()
			if err != nil {
				m.failPipeline(fmt.Errorf("scrcpy stdout pipe: %w", err))
				return false
			}
			ffmpegCmd.Stdin = ingestOut
		}
		ingestErr, _ := ingestCmd.StderrPipe()
		if err := ingestCmd.Start(); err != nil {
			m.failPipeline(fmt.Errorf("start %s: %w", ingestCmd.Path, err))
			return false
		}
		go func() {
			if ingestErr != nil {
				defer ingestErr.Close()
				scanner := bufio.NewScanner(ingestErr)
				for scanner.Scan() {
					line := scanner.Text()
					log.Printf("[scrcpy] %s", line)
					if strings.Contains(line, "v4l2 sink started") {
						sinkOnce.Do(func() { close(sinkReady) })
					}
					if strings.Contains(line, "ERROR:") {
						lastScrcpyErrMu.Lock()
						lastScrcpyErr = strings.TrimSpace(strings.TrimPrefix(line, "ERROR:"))
						lastScrcpyErrMu.Unlock()
					}
				}
			}
		}()
		go func() {
			err := ingestCmd.Wait()
			ingestDone <- err
			if !piped {
				// Stop ffmpeg if v4l2 sink producer exits.
				cancelRunCtx()
			}
		}()
		return true
	}

	if plan.Mode == state.ModeAndroid {
		stdin, err := ffmpegCmd.StdinPipe()
		if err != nil {
			m.failPipeline(fmt.Errorf("ffmpeg stdin pipe: %w", err))
			return
		}
		tcpIngestPipe = stdin
	} else if plan.PipedIngest && plan.Ingest != nil {
		if !startScrcpy(true) {
			return
		}
	} else if plan.V4L2SinkIngest && plan.Ingest != nil {
		if !startScrcpy(false) {
			return
		}
		select {
		case <-sinkReady:
		case err := <-ingestDone:
			lastScrcpyErrMu.Lock()
			scrcpyDetail := lastScrcpyErr
			lastScrcpyErrMu.Unlock()
			if scrcpyDetail != "" {
				m.failPipeline(errors.New("scrcpy: " + scrcpyDetail))
			} else {
				m.failPipeline(fmt.Errorf("scrcpy exited before v4l2 sink started: %v", err))
			}
			return
		case <-time.After(8 * time.Second):
			// Fallback: proceed to open v4l2 if sink started without matching log line.
		case <-ctx.Done():
			return
		}
	}

	ffmpegOut, err := ffmpegCmd.StdoutPipe()
	if err != nil {
		m.failPipeline(fmt.Errorf("ffmpeg stdout pipe: %w", err))
		return
	}
	ffmpegErr, _ := ffmpegCmd.StderrPipe()

	var lastStderrMu sync.Mutex
	var lastStderr string
	go func() {
		scanner := bufio.NewScanner(ffmpegErr)
		for scanner.Scan() {
			line := scanner.Text()
			lastStderrMu.Lock()
			lastStderr = line
			lastStderrMu.Unlock()
			log.Printf("[ffmpeg] %s", line)
		}
	}()

	if err := ffmpegCmd.Start(); err != nil {
		m.failPipeline(fmt.Errorf("start %s: %w", ffmpegCmd.Path, err))
		return
	}

	if tcpIngestPipe != nil {
		go func() {
			if err := ListenTCPVideoIngest(ctx, m.cfg.IngestAddr, tcpIngestPipe); err != nil && ctx.Err() == nil {
				log.Printf("tcp ingest error: %v", err)
			}
		}()
	}

	// Track live FPS from delivered MJPEG preview frames.
	var framesInWindow atomic.Int64
	var bytesInWindow atomic.Int64
	stopMetrics := make(chan struct{})
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopMetrics:
				return
			case <-ticker.C:
				fc := framesInWindow.Swap(0)
				_ = bytesInWindow.Swap(0)
				if fc > 0 {
					m.store.Update(func(s *state.CameraState) {
						s.Telemetry.Status = state.StatusStreaming
						s.Telemetry.FPS = float64(fc)
						s.Telemetry.LatencyMs = 28
					})
				}
			}
		}
	}()

	var firstFrame sync.Once
	readErr := ReadMJPEGStream(ffmpegOut, m.preview, func(sz int) {
		framesInWindow.Add(1)
		bytesInWindow.Add(int64(sz))
		firstFrame.Do(func() {
			m.store.Update(func(s *state.CameraState) {
				s.Telemetry.Status = state.StatusStreaming
				s.Telemetry.LatencyMs = 28
			})
		})
	})
	close(stopMetrics)

	waitErr := ffmpegCmd.Wait()
	if ingestCmd != nil && plan.PipedIngest {
		<-ingestDone
	}

	if ctx.Err() != nil {
		return
	}

	lastStderrMu.Lock()
	errDetail := lastStderr
	lastStderrMu.Unlock()
	lastScrcpyErrMu.Lock()
	scrcpyDetail := lastScrcpyErr
	lastScrcpyErrMu.Unlock()

	if waitErr != nil || (readErr != nil && !errors.Is(readErr, io.EOF)) {
		msg := fmt.Sprintf("pipeline exited: %v", waitErr)
		if scrcpyDetail != "" {
			msg = "scrcpy: " + scrcpyDetail
		} else if errDetail != "" {
			msg = errDetail
		}
		m.failPipeline(errors.New(msg))
	} else {
		m.store.Update(func(s *state.CameraState) {
			s.Telemetry.Status = state.StatusDisconnected
			s.Telemetry.FPS = 0
		})
	}
}

func (m *Manager) resolveWiFiTarget(ctx context.Context, st state.CameraState, adbDevices []string) state.CameraState {
	if st.Connection.Mode != state.ModeWiFi {
		return st
	}

	target := ""
	if st.Connection.WiFiIP != "" {
		target = fmt.Sprintf("%s:%d", st.Connection.WiFiIP, st.Connection.WiFiPort)
	}

	var connectedWireless []string
	targetAlreadyConnected := false
	for _, line := range adbDevices {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[1] != "device" {
			continue
		}
		serial := fields[0]
		if target != "" && serial == target {
			targetAlreadyConnected = true
		}
		if strings.Contains(serial, "._adb-tls-connect._tcp") || strings.Contains(serial, ":") {
			connectedWireless = append(connectedWireless, serial)
		}
	}

	if targetAlreadyConnected {
		return st
	}

	// If explicit ip:port is provided, test `adb connect` quickly before falling back
	// to an already-paired Wireless Debugging TLS session.
	if target != "" && m.cfg.ADBBin != "" {
		if _, err := exec.LookPath(m.cfg.ADBBin); err == nil {
			connCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			out, err := exec.CommandContext(connCtx, m.cfg.ADBBin, "connect", target).CombinedOutput()
			cancel()
			outStr := strings.ToLower(string(out))
			if err == nil && (strings.Contains(outStr, "connected to") || strings.Contains(outStr, "already connected")) {
				return st
			}
		}
	}

	if len(connectedWireless) > 0 {
		log.Printf("WiFi target %q unreachable; using active wireless ADB device %q", target, connectedWireless[0])
		st.Connection.USBSerial = connectedWireless[0]
	}
	return st
}

func (m *Manager) failPipeline(err error) {
	log.Printf("pipeline error: %v", err)
	m.store.Update(func(s *state.CameraState) {
		s.Telemetry.Status = state.StatusError
		s.Telemetry.LastError = err.Error()
		s.Telemetry.FPS = 0
	})
}
