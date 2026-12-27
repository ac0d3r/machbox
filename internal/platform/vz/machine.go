// Package vz runs VMs on Apple's Virtualization.framework. It knows no guest
// system; internal/guest does.
package vz

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/ac0d3r/machbox/internal/platform"

	vz "github.com/Code-Hex/vz/v4"
	"github.com/sirupsen/logrus"
)

// stateCheckInterval bounds how late a stop is noticed if its state
// notification is dropped.
const stateCheckInterval = time.Second

// Machine is a VM on Virtualization.framework.
type Machine struct {
	vm      *vz.VirtualMachine
	display *Display
	wrap    func(net.Conn) net.Conn

	vsockMu sync.Mutex // serializes host→guest Connect

	stateWatchOnce sync.Once
	shutdownOnce   sync.Once
	shutdownCh     chan struct{}

	letSleep func() // set once started
}

var _ platform.Machine = (*Machine)(nil)

// NewMachine returns the VM that boots cfg with opts.
func NewMachine(cfg Config, opts platform.VMOptions) (*Machine, error) {
	vmcfg, err := newVMConfig(cfg, opts)
	if err != nil {
		return nil, fmt.Errorf("create vm configuration: %w", err)
	}
	vm, err := vz.NewVirtualMachine(vmcfg)
	if err != nil {
		return nil, fmt.Errorf("create virtual machine: %w", err)
	}

	return &Machine{
		vm:         vm,
		display:    cfg.Display,
		wrap:       cfg.WrapAgentConn,
		shutdownCh: make(chan struct{}),
	}, nil
}

func (i *Machine) startStateWatcher() {
	i.stateWatchOnce.Do(func() {
		go i.handleStateChanges()
	})
}

func (i *Machine) handleStateChanges() {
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

func (i *Machine) Start() error {
	if err := i.vm.Start(); err != nil {
		return fmt.Errorf("start VM: %w", err)
	}
	i.letSleep = keepAwake()
	i.startStateWatcher()
	return nil
}

func (i *Machine) ShowGraphic() error {
	if i.display == nil {
		return errors.New("the VM has no display")
	}
	w, h := fitWindow(float64(i.display.Width), float64(i.display.Height))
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

func (i *Machine) setShutdownState() {
	i.shutdownOnce.Do(func() {
		close(i.shutdownCh)
		if i.letSleep != nil {
			i.letSleep()
		}
	})
}

func (i *Machine) Shutdown() error {
	if i.vm.State() == vz.VirtualMachineStateStopped {
		i.setShutdownState()
		return nil
	}
	logrus.Debug("Stopping VM")
	return i.vm.Stop()
}

func (i *Machine) AlreadyShutdown() <-chan struct{} {
	return i.shutdownCh
}
