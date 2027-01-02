package commands

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/marcpope/cortendesk-agent/internal/execx"
	"github.com/marcpope/cortendesk-agent/internal/identity"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func platformRustDeskConfig() (func() error, func(context.Context, rustdeskServer) error) {
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	bin := filepath.Join(pf, "RustDesk", "rustdesk.exe")
	return func() error {
			blocked := errors.New("could not establish that RustDesk is absent; existing network settings were not changed")
			if _, err := os.Lstat(bin); !errors.Is(err, os.ErrNotExist) {
				return blocked
			}
			if _, err := rustdeskServiceStatus(); !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
				return blocked
			}
			if !rustdeskRegistryClear(func(path string, view64 bool) error {
				view := uint32(registry.WOW64_32KEY)
				if view64 {
					view = registry.WOW64_64KEY
				}
				key, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE|view)
				if err == nil {
					key.Close()
				}
				return err
			}) {
				return blocked
			}
			if rustdeskFromMSI() || identity.RustDeskRunning() {
				return blocked
			}
			return nil
		}, func(ctx context.Context, server rustdeskServer) error {
			// Wait for the service to start, but do not treat SCM Running as proof
			// that RustDesk's host is ready. --option can still use the disk cache.
			ready, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			for {
				state, err := rustdeskServiceStatus()
				if err == nil && state == svc.Running {
					break
				}
				if err != nil && !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
					return errors.New("could not query the RustDesk service")
				}
				select {
				case <-ready.Done():
					return errors.New("the RustDesk service did not start")
				case <-time.After(time.Second):
				}
			}
			return applyRustDeskServer(ctx, server, func(ctx context.Context, args ...string) ([]byte, error) {
				if len(args) == 3 {
					// Setters do not provide an acknowledgement. Direct argv also
					// preserves the empty relay argument without shell quoting.
					return nil, execx.Run(ctx, 10*time.Second, io.Discard, nil, bin, args...)
				}
				return readRustDeskOption(ctx, bin, args[1])
			})
		}
}

// The Windows release is a GUI executable. Follow RustDesk's Windows CLI
// guidance to pipe its output in PowerShell. Emit only actual lines (including
// a single empty line for an unset relay), not a fabricated line on silence.
// Data are passed in environment variables, never interpolated into the script.
func readRustDeskOption(ctx context.Context, bin, option string) ([]byte, error) {
	const script = `$ErrorActionPreference = 'Stop'; ` +
		`& $env:CORTENDESK_RD_BIN --option $env:CORTENDESK_RD_OPTION | ForEach-Object { [Console]::WriteLine([string]$_) }; ` +
		`if ($LASTEXITCODE -ne 0) { exit 1 }`
	root := os.Getenv("SystemRoot")
	if root == "" {
		return nil, errors.New("Windows system directory is unknown")
	}
	ps := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	var out bytes.Buffer
	err := execx.Run(ctx, 10*time.Second, &out, []string{"CORTENDESK_RD_BIN=" + bin, "CORTENDESK_RD_OPTION=" + option},
		ps, "-NoProfile", "-NonInteractive", "-Command", script)
	return out.Bytes(), err
}

func rustdeskServiceStatus() (svc.State, error) {
	scm, err := mgr.Connect()
	if err != nil {
		return 0, err
	}
	defer scm.Disconnect()
	s, err := scm.OpenService("RustDesk")
	if err != nil {
		return 0, err
	}
	defer s.Close()
	status, err := s.Query()
	return status.State, err
}
