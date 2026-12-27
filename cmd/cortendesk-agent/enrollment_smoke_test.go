package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/marcpope/cortendesk-agent/internal/config"
	"github.com/marcpope/cortendesk-agent/internal/fakeconsole"
)

// Killing the foreground agent doesn't stop its collector subprocesses. Stub
// the shared command boundary (including PowerShell and absolute paths) only
// in this build. macOS needs an ioreg machine ID for the console to enroll it.
func smokeOverlay(t *testing.T, dir string) string {
	t.Helper()
	const stub = `package execx
import ("context"; "io"; "os"; "time")
func Output(_ context.Context, _ time.Duration, name string, args ...string) ([]byte, error) {
	if name == "/usr/sbin/ioreg" && len(args) > 0 && args[0] == "-rd1" {
		return []byte("\"IOPlatformUUID\" = \"smoke-machine\""), nil
	}
	return nil, os.ErrNotExist
}
func Run(context.Context, time.Duration, io.Writer, []string, string, ...string) error {
	return os.ErrNotExist
}
`
	file := filepath.Join(dir, "execx.go")
	if err := os.WriteFile(file, []byte(stub), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]map[string]string{
		"Replace": {"../../internal/execx/execx.go": file},
	})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return overlay
}

// Exercise the foreground agent with in-process collection and a loopback
// console. The existing CI matrix runs this on all three operating systems.
// This does not install, start, or modify an operating-system service.
func TestForegroundEnrollmentSmoke(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cortendesk-agent")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelBuild()
	if output, err := exec.CommandContext(buildCtx, "go", "build", "-overlay", smokeOverlay(t, dir), "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build agent: %v\n%s", err, output)
	}

	const token = "cde_smoke_valid_fixture"
	const rejected = "cde_smoke_rejected_fixture"
	const enroll = "/agent/v1/enroll"
	const report = "/agent/v1/report"
	console := fakeconsole.New(token, 3600, true)
	t.Cleanup(console.Close)
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, console.CAPEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.json")
	seed := func(value string) {
		t.Helper()
		if err := config.Save(path, &config.Config{Server: console.URL(), CAFile: ca, Token: value, DisableCommands: true}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() *config.Config {
		t.Helper()
		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	run := func(pathToObserve string, status int, diagnostic string) {
		t.Helper()
		// Only the first request after the previous process was reaped counts.
		count := len(console.Requests(pathToObserve)) + 1
		logPath := filepath.Join(t.TempDir(), "agent.log")
		log, err := os.Create(logPath)
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "run", "--foreground", "--config", path)
		// gopsutil also looks up helpers such as netstat and loginctl outside execx.
		cmd.Env = append(os.Environ(), "PATH="+t.TempDir())
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		stopped := false
		defer func() {
			if !stopped {
				cancel()
				<-done
			}
		}()
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case err := <-done:
				stopped = true
				t.Fatalf("agent exited before %s was observed: %v", pathToObserve, err)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s status %d and expected diagnostic", pathToObserve, status)
			case <-tick.C:
			}
			calls := console.Requests(pathToObserve)
			if len(calls) < count {
				continue
			}
			if calls[count-1].Status != status {
				t.Fatalf("%s request %d returned %d, want %d", pathToObserve, count, calls[count-1].Status, status)
			}
			output, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(output, []byte(diagnostic)) {
				continue
			}
			cancel()
			<-done
			stopped = true
			output, err = os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range []string{token, rejected} {
				if bytes.Contains(output, []byte(value)) {
					t.Fatal("agent output exposed an enrollment token")
				}
			}
			return
		}
	}

	seed(rejected)
	run(enroll, 401, "enrollment token rejected")
	if len(console.Requests(enroll)) != 1 || read().Enrolled() || len(console.Requests(report)) != 0 {
		t.Fatal("rejected enrollment retried, created an identity or sent a report")
	}

	seed(token)
	run(report, 200, "")
	if calls := console.Requests(enroll); len(calls) != 2 || calls[1].Status != 201 {
		t.Fatal("expected one successful enrollment (HTTP 201) after rejection")
	}
	first := read()
	if !first.Enrolled() || first.Token != "" {
		t.Fatal("successful enrollment did not persist the identity and remove the token")
	}

	run(report, 200, "")
	second := read()
	if len(console.Requests(enroll)) != 2 || second.AgentID != first.AgentID || second.Secret != first.Secret {
		t.Fatal("process restart failed to reuse the enrolled identity")
	}
}
