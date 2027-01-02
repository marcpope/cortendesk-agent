//go:build !windows

package commands

import "context"

func platformRustDeskConfig() (func() error, func(context.Context, rustdeskServer) error) {
	return nil, nil
}
