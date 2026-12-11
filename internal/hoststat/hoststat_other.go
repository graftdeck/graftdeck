//go:build !linux && !darwin

package hoststat

func cpuNow() (cpuSample, bool)     { return cpuSample{}, false }
func load1() float64                { return 0 }
func memory() (total, used float64) { return 0, 0 }

func psCPU(int) float64 { return 0 }
