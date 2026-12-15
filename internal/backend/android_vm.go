package backend

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/graftdeck/graftdeck/internal/config"
)

type androidVM interface {
	list(context.Context) ([]androidVMGroup, error)
	image(context.Context) error
	create(ctx context.Context, group, model string, slot int) error
	start(ctx context.Context, group, model string, inst androidVMInstance) error
	bootFailure(group string) error
	stop(context.Context, string, androidVMInstance) error
	remove(ctx context.Context, group string, listed bool) error
	reservePorts(map[int]bool, int)
	serial(androidVMInstance) (string, error)
	connect(ctx context.Context, group, serial string) error
	verifyTransport(ctx context.Context, group, serial, transport string) error
}

func (a *Android) vm() androidVM {
	switch {
	case a.cfg.IsEmulator():
		return emulatorVM{a}
	case a.cfg.IsPhysical():
		return physicalVM{a}
	}
	return cuttlefishVM{a}
}

func (a *Android) runtime() string {
	switch {
	case a.cfg.IsEmulator():
		return a.cfg.Emulator.SystemImage
	case a.cfg.IsPhysical():
		return "" // each phone runs its own Android
	}
	return a.cfg.Build
}

func (a *Android) engineName() string {
	switch {
	case a.cfg.IsEmulator():
		return "Android Emulator"
	case a.cfg.IsPhysical():
		return "physical phone"
	}
	return "Cuttlefish"
}

func (a *Android) bootTimeout() time.Duration {
	if a.cfg.IsEmulator() {
		return config.Dur(a.cfg.Emulator.BootTimeout)
	}
	return config.Dur(a.cfg.BootTimeout)
}

func (a *Android) bootPoll() time.Duration {
	if a.cfg.IsEmulator() {
		return config.Dur(a.cfg.Emulator.BootPoll)
	}
	return androidBootPoll
}

func (a *Android) probeTimeout() time.Duration {
	if a.cfg.IsEmulator() {
		return config.Dur(a.cfg.Emulator.ProbeTimeout)
	}
	return 5 * time.Second
}

func (a *Android) fleet(ctx context.Context) ([]androidVMGroup, error) { return a.vm().list(ctx) }

type androidVMInstance struct {
	Name             string `json:"instance_name"`
	Status           string `json:"status"`
	Port             int    `json:"adb_port"`
	isolatedLoopback bool
}

type androidVMGroup struct {
	Name          string              `json:"group_name"`
	Home          string              `json:"home"`
	HomeDirectory string              `json:"home_directory"`
	AssemblyDir   string              `json:"assembly_dir"`
	Instances     []androidVMInstance `json:"instances"`
}

func (i androidVMInstance) modelID() string {
	id, _, _ := strings.Cut(i.Name, "n")
	return id
}

func (i androidVMInstance) number() int {
	_, text, _ := strings.Cut(i.Name, "n")
	n, _ := strconv.Atoi(text)
	return n
}

func (a *Android) model(i androidVMInstance) string {
	for name := range a.cfg.Models {
		if androidModelID(name) == i.modelID() {
			return name
		}
	}
	return a.engineName()
}

func findAndroidVM(groups []androidVMGroup, group string) *androidVMGroup {
	for i := range groups {
		if groups[i].Name == group {
			return &groups[i]
		}
	}
	return nil
}
