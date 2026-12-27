package macos

import (
	"fmt"
	"sync"
	"time"

	"github.com/ac0d3r/machbox/internal/platform"

	vz "github.com/Code-Hex/vz/v4"
	"github.com/sirupsen/logrus"
)

// stateCheckInterval bounds how late a stop is noticed if its state
// notification is dropped.
const stateCheckInterval = time.Second

// machine is a VM on Virtualization.framework.
type machine struct {
	vm *vz.VirtualMachine

	vsockMu sync.Mutex // serializes host→guest Connect

	stateWatchOnce sync.Once
	shutdownOnce   sync.Once
	shutdownCh     chan struct{}
}

func newMachine(bundle *Bundle, opts platform.VMOptions) (*machine, error) {
	cfg, err := newVMConfig(bundle, opts)
	if err != nil {
		return nil, fmt.Errorf("create vm configuration: %w", err)
	}
	vm, err := vz.NewVirtualMachine(cfg)
	if err != nil {
		return nil, fmt.Errorf("create virtual machine: %w", err)
	}

	return &machine{
		vm:         vm,
		shutdownCh: make(chan struct{}),
	}, nil
}

func (i *machine) startStateWatcher() {
	i.stateWatchOnce.Do(func() {
		go i.handleStateChanges()
	})
}

func (i *machine) handleStateChanges() {
	ch := make(chan vz.VirtualMachineState, 4)
	stop, err := i.vm.StateChangedNotify(ch)
	if err != nil {
		logrus.Warnf("watch VM state: %v", err)
		return
	}
	defer stop()

	// Runs until the VM stops, also after the caller's context is cancelled:
	// callers stop the VM then and wait on AlreadyShutdown.
	tick := time.NewTicker(stateCheckInterval)
	defer tick.Stop()
	for {
		// Notifications may be dropped or stale, so State() is authoritative;
		// checking it first also covers a stop before registration.
		if i.vm.State() == vz.VirtualMachineStateStopped {
			logrus.Debug("VM stopped")
			i.setShutdownState()
			return
		}

		select {
		case state := <-ch:
			if state == vz.VirtualMachineStateRunning {
				logrus.Debug("VM started")
			}
		case <-tick.C:
		}
	}
}

func (i *machine) Start() error {
	if err := i.vm.Start(); err != nil {
		return fmt.Errorf("start VM: %w", err)
	}
	i.startStateWatcher()
	return nil
}

func (i *machine) ShowGraphic() error {
	w, h := fitWindow(float64(displayWidth), float64(displayHeight))
	if err := i.vm.StartGraphicApplication(
		w,
		h,
		vz.WithWindowTitle("machbox"),
		vz.WithController(true),
	); err != nil {
		return fmt.Errorf("start graphic application: %w", err)
	}
	return nil
}

func (i *machine) setShutdownState() {
	i.shutdownOnce.Do(func() {
		close(i.shutdownCh)
	})
}

func (i *machine) Shutdown() error {
	if i.vm.State() == vz.VirtualMachineStateStopped {
		i.setShutdownState()
		return nil
	}
	logrus.Debug("Stopping VM")
	return i.vm.Stop()
}

func (i *machine) AlreadyShutdown() <-chan struct{} {
	return i.shutdownCh
}
