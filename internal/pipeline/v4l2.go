package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// V4L2Status describes the probed state of the target v4l2loopback device.
type V4L2Status struct {
	Device      string   `json:"device"`
	Exists      bool     `json:"exists"`
	Writable    bool     `json:"writable"`
	Driver      string   `json:"driver,omitempty"`
	Card        string   `json:"card,omitempty"`
	Summary     string   `json:"summary"`
	SetupCmd    []string `json:"setupCmd"`
	SetupCmdStr string   `json:"setupCmdStr"`
}

// BuildV4L2SetupCommand returns the modprobe command to create a v4l2loopback device
// compatible with Chrome, OBS, Zoom, and Meet on Linux.
func BuildV4L2SetupCommand(device string) []string {
	videoNr := "10"
	if strings.HasPrefix(device, "/dev/video") {
		if suffix := strings.TrimPrefix(device, "/dev/video"); suffix != "" {
			videoNr = suffix
		}
	}
	return []string{
		"sudo", "modprobe", "v4l2loopback",
		"devices=1",
		"video_nr=" + videoNr,
		"card_label=PhoneCam Virtual Camera",
		"exclusive_caps=1",
	}
}

// InspectV4L2Device checks whether the target device exists, is writable,
// and queries `v4l2-ctl --device=<dev> --info` if available.
func InspectV4L2Device(ctx context.Context, v4l2CtlBin, device string) V4L2Status {
	setupCmd := BuildV4L2SetupCommand(device)
	status := V4L2Status{
		Device:      device,
		SetupCmd:    setupCmd,
		SetupCmdStr: strings.Join(setupCmd, " "),
	}

	info, err := os.Stat(device)
	if err != nil {
		status.Summary = fmt.Sprintf("%s not found; load v4l2loopback kernel module", device)
		return status
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		status.Summary = fmt.Sprintf("%s exists but is not a character video device", device)
		return status
	}
	status.Exists = true

	if f, openErr := os.OpenFile(device, os.O_WRONLY, 0); openErr == nil {
		_ = f.Close()
		status.Writable = true
	}

	if v4l2CtlBin != "" {
		if _, lookErr := exec.LookPath(v4l2CtlBin); lookErr == nil {
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			out, cmdErr := exec.CommandContext(probeCtx, v4l2CtlBin, "--device="+device, "--info").CombinedOutput()
			if cmdErr == nil {
				for _, line := range strings.Split(string(out), "\n") {
					trimmed := strings.TrimSpace(line)
					if strings.HasPrefix(trimmed, "Driver name") {
						status.Driver = strings.TrimSpace(strings.SplitN(trimmed, ":", 2)[1])
					} else if strings.HasPrefix(trimmed, "Card type") {
						status.Card = strings.TrimSpace(strings.SplitN(trimmed, ":", 2)[1])
					}
				}
			}
		}
	}

	if status.Writable {
		if status.Card != "" {
			status.Summary = fmt.Sprintf("Ready (%s)", status.Card)
		} else {
			status.Summary = "Ready for output"
		}
	} else {
		status.Summary = fmt.Sprintf("%s exists (check video group permissions)", device)
	}
	return status
}
