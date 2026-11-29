package agent

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// TestOSServiceControllerRebootCommands pins the exact host command per OS and
// the preflight; nothing here ever runs a real reboot (the runner is injected).
func TestOSServiceControllerRebootCommands(t *testing.T) {
	oldEUID, oldLook := rebootEUID, rebootLookPath
	t.Cleanup(func() { rebootEUID, rebootLookPath = oldEUID, oldLook })

	type call struct {
		name string
		args []string
	}
	var calls []call
	newCtrl := func(goos string) *osServiceController {
		calls = nil
		return &osServiceController{
			goos: goos,
			run: func(_ context.Context, name string, args ...string) ([]byte, error) {
				calls = append(calls, call{name, append([]string(nil), args...)})
				return nil, nil
			},
		}
	}
	have := func(tools ...string) {
		rebootLookPath = func(file string) (string, error) {
			for _, t := range tools {
				if t == file {
					return "/bin/" + file, nil
				}
			}
			return "", exec.ErrNotFound
		}
	}
	ctx := context.Background()
	rebootEUID = func() int { return 0 }

	// Linux with systemd.
	have("systemctl", "shutdown")
	c := newCtrl("linux")
	if err := c.CanReboot(); err != nil {
		t.Fatalf("linux CanReboot: %v", err)
	}
	if err := c.Reboot(ctx); err != nil {
		t.Fatalf("linux Reboot: %v", err)
	}
	if len(calls) != 1 || calls[0].name != "systemctl" || strings.Join(calls[0].args, " ") != "reboot --no-block" {
		t.Errorf("linux reboot calls = %+v, want systemctl reboot --no-block", calls)
	}

	// Linux without systemctl falls back to shutdown.
	have("shutdown")
	c = newCtrl("linux")
	if err := c.Reboot(ctx); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].name != "shutdown" || strings.Join(calls[0].args, " ") != "-r now" {
		t.Errorf("linux fallback calls = %+v, want shutdown -r now", calls)
	}

	// Linux with no tool at all.
	have()
	c = newCtrl("linux")
	if err := c.CanReboot(); err == nil {
		t.Error("linux without tools: CanReboot = nil, want error")
	}
	if err := c.Reboot(ctx); err == nil || len(calls) != 0 {
		t.Errorf("linux without tools: Reboot = %v calls=%+v, want error and no command", err, calls)
	}

	// macOS.
	have("/sbin/shutdown")
	c = newCtrl("darwin")
	if err := c.CanReboot(); err != nil {
		t.Fatalf("darwin CanReboot: %v", err)
	}
	if err := c.Reboot(ctx); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].name != "/sbin/shutdown" || strings.Join(calls[0].args, " ") != "-r now" {
		t.Errorf("darwin calls = %+v, want /sbin/shutdown -r now", calls)
	}

	// Unsupported OS.
	c = newCtrl("windows")
	if err := c.CanReboot(); err == nil || !strings.Contains(err.Error(), "unsupported OS") {
		t.Errorf("windows CanReboot = %v, want unsupported OS", err)
	}
	if err := c.Reboot(ctx); err == nil || len(calls) != 0 {
		t.Errorf("windows Reboot = %v calls=%+v, want error and no command", err, calls)
	}

	// Not root: refused before any command.
	have("systemctl")
	rebootEUID = func() int { return 1000 }
	c = newCtrl("linux")
	if err := c.CanReboot(); err == nil || !strings.Contains(err.Error(), "not running as root") {
		t.Errorf("non-root CanReboot = %v, want not running as root", err)
	}

	// A failing command surfaces its error.
	rebootEUID = func() int { return 0 }
	c = &osServiceController{goos: "linux", run: func(context.Context, string, ...string) ([]byte, error) {
		return []byte("denied"), errors.New("exit 1")
	}}
	if err := c.Reboot(ctx); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("failing Reboot = %v, want error containing the command output", err)
	}
}
