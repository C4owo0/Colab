//go:build windows

package winservice

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	ServiceName = "MediaVaultLocal"
	DisplayName = "Media Vault Local Server"
	Description = "Private localhost media library server (Go + SvelteKit + Drive Range Proxy)"
)

type runner struct {
	runFn func(ctx context.Context) error
}

func (r *runner) Execute(_ []string, changes <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- r.runFn(ctx)
	}()

	status <- svc.Status{State: svc.Running, Accepts: accepted}

	for {
		select {
		case err := <-errCh:
			if err != nil {
				status <- svc.Status{State: svc.Stopped}
				return false, 1
			}
			status <- svc.Status{State: svc.Stopped}
			return false, 0
		case req := <-changes:
			switch req.Cmd {
			case svc.Interrogate:
				status <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				<-errCh
				status <- svc.Status{State: svc.Stopped}
				return false, 0
			}
		}
	}
}

func IsWindowsService() bool {
	ok, err := svc.IsWindowsService()
	return err == nil && ok
}

func RunService(runFn func(ctx context.Context) error) error {
	return svc.Run(ServiceName, &runner{runFn: runFn})
}

func Install(envPath, serviceUser, servicePassword string) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	exePath, err = filepath.Abs(exePath)
	if err != nil {
		return err
	}

	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect SCM (run PowerShell as Administrator): %w", err)
	}
	defer m.Disconnect()

	if existing, err := m.OpenService(ServiceName); err == nil {
		existing.Close()
		return fmt.Errorf("service %s already exists", ServiceName)
	}

	args := []string{"serve"}
	if envPath != "" {
		absEnv, _ := filepath.Abs(envPath)
		args = append(args, "-env", absEnv)
	}

	svcCfg := mgr.Config{
		DisplayName: DisplayName,
		Description: Description,
		StartType:   mgr.StartAutomatic,
	}
	if serviceUser != "" {
		svcCfg.ServiceStartName = serviceUser
		svcCfg.Password = servicePassword
	}

	s, err := m.CreateService(ServiceName, exePath, svcCfg, args...)
	if err != nil {
		return fmt.Errorf("create service: %w", err)
	}
	defer s.Close()
	return nil
}

func Uninstall() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect SCM (run PowerShell as Administrator): %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(ServiceName)
	if err != nil {
		return err
	}
	defer s.Close()
	_, _ = s.Control(svc.Stop)
	return s.Delete()
}
