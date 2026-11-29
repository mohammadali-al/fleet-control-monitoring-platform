package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	osexec "os/exec"
	"time"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/channel"
)

// rebootDelay is how long the agent waits after acknowledging a reboot request
// before it runs the host command, so the acknowledgement reaches the main
// server first. A variable so tests can shorten it.
var rebootDelay = 2 * time.Second

// Host probes, replaceable in tests so no test ever depends on the real
// privilege or tools of the machine it runs on.
var (
	rebootEUID     = os.Geteuid
	rebootLookPath = osexec.LookPath
)

// HostRebooter is an optional extension of ServiceController that reboots the
// whole host (not just the agent service). CanReboot is a synchronous
// preflight (privilege, tool present, supported OS) whose error goes straight
// back to the operator; Reboot runs the host command.
type HostRebooter interface {
	CanReboot() error
	Reboot(ctx context.Context) error
}

// rebootCommand returns the host reboot command for the controller's OS, or an
// error when the OS is unsupported or no suitable tool is installed.
func (c *osServiceController) rebootCommand() (string, []string, error) {
	switch c.goos {
	case "linux":
		if _, err := rebootLookPath("systemctl"); err == nil {
			return "systemctl", []string{"reboot", "--no-block"}, nil
		}
		if _, err := rebootLookPath("shutdown"); err == nil {
			return "shutdown", []string{"-r", "now"}, nil
		}
		return "", nil, errors.New("host reboot unavailable: neither systemctl nor shutdown found")
	case "darwin":
		if _, err := rebootLookPath("/sbin/shutdown"); err != nil {
			return "", nil, errors.New("host reboot unavailable: /sbin/shutdown not found")
		}
		return "/sbin/shutdown", []string{"-r", "now"}, nil
	default:
		return "", nil, fmt.Errorf("host reboot: unsupported OS %q", c.goos)
	}
}

// CanReboot reports why this agent cannot reboot its host, or nil.
func (c *osServiceController) CanReboot() error {
	if _, _, err := c.rebootCommand(); err != nil {
		return err
	}
	if rebootEUID() != 0 {
		return errors.New("host reboot refused: the agent is not running as root")
	}
	return nil
}

// Reboot asks the host to reboot. systemctl is run with --no-block so it
// returns once the job is queued; the host then stops the agent as part of
// shutdown and systemd/launchd starts it again after boot.
func (c *osServiceController) Reboot(ctx context.Context) error {
	name, args, err := c.rebootCommand()
	if err != nil {
		return err
	}
	return c.exec(ctx, name, args...)
}

// scheduleHostReboot validates a reboot request and, when it may proceed, marks
// res as acknowledged ("rebooting") and starts the deferred host command. The
// caller sends res right after, so the acknowledgement goes out before the
// reboot; a failure of the deferred command is only logged here (the panel
// reports "reboot not observed").
func scheduleHostReboot(log *slog.Logger, ctrl ServiceController, res *channel.ServiceControlResultPayload) {
	rb, ok := ctrl.(HostRebooter)
	if !ok {
		res.Error = "host reboot not supported by this agent"
		log.Warn("service-control reboot unsupported", "component", "fleet-agent")
		return
	}
	if err := rb.CanReboot(); err != nil {
		res.Error = err.Error()
		log.Warn("service-control reboot refused", "component", "fleet-agent", "err", err)
		return
	}
	res.OK = true
	res.State = "rebooting"
	log.Warn("host reboot requested by the main server", "component", "fleet-agent", "delay", rebootDelay)
	delay := rebootDelay
	go func() {
		time.Sleep(delay)
		if err := rb.Reboot(context.Background()); err != nil {
			log.Error("host reboot failed", "component", "fleet-agent", "err", err)
		}
	}()
}
