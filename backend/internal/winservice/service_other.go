//go:build !windows

package winservice

import (
	"context"
	"errors"
)

const ServiceName = "MediaVaultLocal"

func IsWindowsService() bool { return false }
func RunService(_ func(ctx context.Context) error) error {
	return errors.New("windows service only supported on Windows")
}
func Install(_, _, _ string) error { return errors.New("windows service only supported on Windows") }
func Uninstall() error             { return errors.New("windows service only supported on Windows") }
