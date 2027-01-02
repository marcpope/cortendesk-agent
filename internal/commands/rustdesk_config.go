package commands

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

const uninstallKey = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall`

// rustdeskRegistryClear is the configured install's Windows registry check.
func rustdeskRegistryClear(probe func(path string, view64 bool) error) bool {
	for _, view64 := range []bool{true, false} {
		// RustDesk 1.5.5's get_valid_subkey recognizes its MSI InstallState,
		// Inno Setup AppId and native EXE uninstall key. A key is evidence of
		// an install even when its InstallLocation is missing or unreadable.
		for _, path := range []string{
			`SOFTWARE\RustDesk\InstallState\RustDesk`,
			uninstallKey + `\{54E86BC2-6C85-41F3-A9EB-1A94AC9B1F93}_is1`,
			uninstallKey + `\RustDesk`,
		} {
			if !errors.Is(probe(path, view64), fs.ErrNotExist) {
				return false
			}
		}
	}
	return true
}

// Only the native RustDesk network settings are accepted. Neither passwords
// nor arbitrary options can be carried in the install command.
type rustdeskServer struct {
	IDServer  string `json:"id_server"`
	Relay     string `json:"relay_server"`
	PublicKey string `json:"public_key"`
}

var rustdeskHostLabel = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func validRustDeskAddress(addr string) bool {
	if len(addr) == 0 || len(addr) > 255 {
		return false
	}
	if ip, err := netip.ParseAddr(addr); err == nil {
		return ip.Zone() == ""
	}
	host := addr
	if strings.ContainsAny(addr, ":[]") {
		var port string
		var err error
		host, port, err = net.SplitHostPort(addr)
		if err != nil || port == "" || strings.Trim(port, "0123456789") != "" {
			return false
		}
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == ""
	}
	for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		if !rustdeskHostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func (p rustdeskServer) validate() error {
	if !validRustDeskAddress(p.IDServer) {
		return errors.New("invalid RustDesk ID server address")
	}
	if p.Relay != "" && !validRustDeskAddress(p.Relay) {
		return errors.New("invalid RustDesk relay server address")
	}
	key, err := base64.StdEncoding.Strict().DecodeString(p.PublicKey)
	if err != nil || len(key) != 32 || base64.StdEncoding.EncodeToString(key) != p.PublicKey {
		return errors.New("invalid RustDesk server public key")
	}
	return nil
}

func applyRustDeskServer(ctx context.Context, p rustdeskServer, run func(context.Context, ...string) ([]byte, error)) error {
	options := [][2]string{{"key", p.PublicKey}, {"relay-server", p.Relay}, {"custom-rendezvous-server", p.IDServer}}
	for _, option := range options {
		if _, err := run(ctx, "--option", option[0], option[1]); err != nil {
			return fmt.Errorf("could not set %s: %w", option[0], err)
		}
	}
	for _, option := range options {
		got, err := run(ctx, "--option", option[0])
		// Match exactly one line. In particular, a blank relay is different from
		// a GUI subprocess returning no stdout or unexpected extra output.
		if err != nil || (string(got) != option[1]+"\r\n" && string(got) != option[1]+"\n") {
			return fmt.Errorf("%s did not read back as requested", option[0])
		}
	}
	return nil
}
