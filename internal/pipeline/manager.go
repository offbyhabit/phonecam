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
	androidSrc *AndroidStreamSource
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

// StartAndroidIngestServer starts the always-on TCP listener on cfg.IngestAddr (e.g. :9000)
// so the native Android companion app can connect over LAN Wi-Fi or USB adb reverse at any time.
func (m *Manager) StartAndroidIngestServer(parentCtx context.Context) error {
	if m.cfg.IngestAddr == "" {
		return nil
	}
	return StartPersistentTCPServer(parentCtx, m.cfg.IngestAddr, func(src *AndroidStreamSource) {
		m.handleIncomingAndroidStream(parentCtx, src)
	})
}

func (m *Manager) handleIncomingAndroidStream(parentCtx context.Context, src *AndroidStreamSource) {
	m.Stop()

	m.mu.Lock()
	m.androidSrc = src
	m.mu.Unlock()

	m.store.Update(func(s *state.CameraState) {
		s.Connection.Mode = state.ModeAndroid
		s.Telemetry.Status = state.StatusConnecting
		s.Telemetry.LastError = ""
		s.Telemetry.StartedAt = time.Now()
		s.Telemetry.UptimeSec = 0
	})

	if err := m.launchAndroidFFmpeg(parentCtx, src, false); err != nil {
		src.Close()
		m.failPipeline(err)
		return
	}

	// Wait for the TCP source to close, then let FFmpeg finish draining stdin EOF
	// before clearing active source state.
	select {
	case <-src.Done():
	case <-parentCtx.Done():
		m.stopRunOnly()
	}

	m.mu.Lock()
	isSame := m.androidSrc == src
	doneCh := m.runDone
	if isSame {
		m.androidSrc = nil
	}
	m.mu.Unlock()
	if isSame && doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			m.stopRunOnly()
		}
	}
}

func (m *Manager) launchAndroidFFmpeg(parentCtx context.Context, src *AndroidStreamSource, waitForKeyframe bool) error {
	report := m.Probe(parentCtx)
	if !report.FFmpegFound {
		return fmt.Errorf("ffmpeg binary %q not found", m.cfg.FFmpegBin)
	}

	st := m.store.Snapshot()
	writeV4L2 := report.V4L2.Exists && report.V4L2.Writable
	plan := BuildAndroidPlan(m.cfg, st, m.aiStage, writeV4L2, src.Codec)

	pr, pw := io.Pipe()
	src.AttachSink(pw, waitForKeyframe)

	ctx, cancel := context.WithCancel(parentCtx)
	done := make(chan struct{})
	m.mu.Lock()
	m.cancelRun = cancel
	m.runDone = done
	m.mu.Unlock()

	ffmpegCmd := exec.CommandContext(ctx, plan.Filter.Binary, plan.Filter.Args...)
	ffmpegCmd.Stdin = pr

	go func() {
		defer close(done)
		defer pr.Close()
		m.runFFmpegOutputLoop(ctx, ffmpegCmd, nil, nil, nil)
	}()
	return nil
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

// ScheduleRestart debounces pipeline restarts when UI sliders or orientation controls change.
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
		m.mu.Lock()
		src := m.androidSrc
		m.mu.Unlock()
		if m.store.Snapshot().Connection.Mode == state.ModeAndroid && src != nil {
			// Keep the Android TCP socket alive and swap only the FFmpeg filter process.
			m.stopRunOnly()
			if err := m.launchAndroidFFmpeg(parentCtx, src, true); err != nil {
				log.Printf("android filter restart error: %v", err)
			}
			return
		}
		if err := m.Start(parentCtx); err != nil {
			log.Printf("pipeline restart error: %v", err)
		}
	})
}

func (m *Manager) stopRunOnly() {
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
}

// Stop terminates any running ingest or filter processes.
func (m *Manager) Stop() {
	m.mu.Lock()
	src := m.androidSrc
	m.androidSrc = nil
	m.mu.Unlock()
	if src != nil {
		src.Close()
	}
	m.stopRunOnly()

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
		// In manual ModeAndroid start, keep pipeline idle until Android connects to :9000.
		m.store.Update(func(s *state.CameraState) {
			s.Telemetry.Status = state.StatusConnecting
		})
		<-ctx.Done()
		return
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

	m.runFFmpegOutputLoop(ctx, ffmpegCmd, ingestCmd, ingestDone, func() string {
		lastScrcpyErrMu.Lock()
		defer lastScrcpyErrMu.Unlock()
		return lastScrcpyErr
	})
}

func (m *Manager) runFFmpegOutputLoop(
	ctx context.Context,
	ffmpegCmd *exec.Cmd,
	ingestCmd *exec.Cmd,
	ingestDone chan error,
	scrcpyErrFn func() string,
) {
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

	var framesInWindow atomic.Int64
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
		firstFrame.Do(func() {
			m.store.Update(func(s *state.CameraState) {
				s.Telemetry.Status = state.StatusStreaming
				s.Telemetry.LatencyMs = 28
			})
		})
	})
	close(stopMetrics)

	waitErr := ffmpegCmd.Wait()
	if ingestCmd != nil && ingestDone != nil {
		select {
		case <-ingestDone:
		case <-time.After(1 * time.Second):
		}
	}

	if ctx.Err() != nil {
		return
	}

	lastStderrMu.Lock()
	errDetail := lastStderr
	lastStderrMu.Unlock()
	scrcpyDetail := ""
	if scrcpyErrFn != nil {
		scrcpyDetail = scrcpyErrFn()
	}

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
