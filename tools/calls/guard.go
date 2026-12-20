package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const guardSamples = 10 * time.Second
const telemetryFreshness = 35 * time.Second

var ErrDeviceGuard = errors.New("Calls device protection is limiting new sessions")

// DeviceGuardConfig is opt-in. The host supervisor publishes a small local, atomic report with
// real platform readings. NovaBase never acquires Android privileges to read
// restricted sensors or to edit the supervisor's cgroup configuration.
type DeviceGuardConfig struct {
	TelemetryFile string
	CgroupV2      bool
}

type GuardStatus struct {
	Mode             string   `json:"mode"` // off, normal, audio_only, protected
	Reasons          []string `json:"reasons,omitempty"`
	TelemetryFresh   bool     `json:"telemetryFresh"`
	BatteryPercent   *float64 `json:"batteryPercent,omitempty"`
	BatteryTempC     *float64 `json:"batteryTempC,omitempty"`
	Charging         *bool    `json:"charging,omitempty"`
	CgroupBytes      *uint64  `json:"cgroupBytes,omitempty"`
	CgroupLimitBytes *uint64  `json:"cgroupLimitBytes,omitempty"`
	CgroupCPUQuota   *float64 `json:"cgroupCPUQuota,omitempty"`
}

type nodeGuard struct {
	cfg         DeviceGuardConfig
	current     atomic.Pointer[GuardStatus]
	coolSamples int // monitor goroutine only
}

type deviceReading struct {
	SampledAt      time.Time `json:"sampledAt"`
	BatteryPercent *float64  `json:"batteryPercent"`
	BatteryTempC   *float64  `json:"batteryTempC"`
	Charging       *bool     `json:"charging"`
}

func newGuard(cfg DeviceGuardConfig) *nodeGuard {
	g := &nodeGuard{cfg: cfg}
	status := GuardStatus{Mode: "off"}
	if cfg.TelemetryFile != "" || cfg.CgroupV2 {
		status.Mode = "normal"
	}
	g.current.Store(&status)
	return g
}
func (g *nodeGuard) status() GuardStatus {
	if g == nil {
		return GuardStatus{Mode: "off"}
	}
	return *g.current.Load()
}
func (g *nodeGuard) audioOnly() bool {
	if g == nil {
		return false
	}
	s := g.current.Load().Mode
	return s == "audio_only" || s == "protected"
}
func (g *nodeGuard) protected() bool { return g != nil && g.current.Load().Mode == "protected" }

func readBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > maxBytes {
		return nil, errors.New("Calls device report is oversized")
	}
	return b, nil
}

func loadDeviceReading(path string, now time.Time) (deviceReading, error) {
	var r deviceReading
	info, err := os.Stat(path)
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() {
		return r, errors.New("Calls device report must be a regular file")
	}
	b, err := readBounded(path, 4096)
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal(b, &r); err != nil {
		return r, err
	}
	if r.SampledAt.Before(now.Add(-telemetryFreshness)) || r.SampledAt.After(now.Add(5*time.Second)) || r.BatteryTempC == nil || r.BatteryPercent == nil || r.Charging == nil {
		return r, errors.New("Calls device report is stale or missing sensor values")
	}
	if *r.BatteryPercent < 0 || *r.BatteryPercent > 100 || *r.BatteryTempC < -30 || *r.BatteryTempC > 90 {
		return r, errors.New("Calls device report contains an invalid sensor reading")
	}
	return r, nil
}

// cgroupV2Reading reads only the current process's cgroup v2 limits. Unknown
// or unlimited values are reported as such, not fabricated as enforcement.
func cgroupV2Reading() (current, limit *uint64, cpuQuota *float64) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" {
		return nil, nil, nil
	}
	b, err := readBounded("/proc/self/cgroup", 16<<10)
	if err != nil {
		return nil, nil, nil
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "0::/") {
			continue
		}
		cgroup := filepath.Join("/sys/fs/cgroup", filepath.Clean(strings.TrimPrefix(line, "0::")))
		read := func(name string) string {
			v, err := readBounded(filepath.Join(cgroup, name), 256)
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(v))
		}
		if n, e := strconv.ParseUint(read("memory.current"), 10, 64); e == nil {
			current = &n
		}
		if n, e := strconv.ParseUint(read("memory.max"), 10, 64); e == nil && n > 0 {
			limit = &n
		}
		if cpu := strings.Fields(read("cpu.max")); len(cpu) == 2 {
			n, e1 := strconv.ParseUint(cpu[0], 10, 64)
			p, e2 := strconv.ParseUint(cpu[1], 10, 64)
			if e1 == nil && e2 == nil && p > 0 && n > 0 {
				usage := float64(n) / float64(p)
				cpuQuota = &usage
			}
		}
		return current, limit, cpuQuota
	}
	return nil, nil, nil
}

func (g *nodeGuard) sample(now time.Time) bool {
	if g.cfg.TelemetryFile == "" && !g.cfg.CgroupV2 {
		return false
	}
	status := GuardStatus{Mode: "normal"}
	pressure := func(mode, reason string) {
		status.Reasons = append(status.Reasons, reason)
		if status.Mode != "protected" {
			status.Mode = mode
		}
	}
	if g.cfg.TelemetryFile != "" {
		reading, err := loadDeviceReading(g.cfg.TelemetryFile, now)
		if err != nil {
			pressure("audio_only", "battery_temperature_report_unavailable")
		} else {
			status.TelemetryFresh = true
			status.BatteryPercent = reading.BatteryPercent
			status.BatteryTempC = reading.BatteryTempC
			status.Charging = reading.Charging
			if *reading.BatteryTempC >= 47 {
				pressure("protected", "battery_temperature_critical")
			} else if *reading.BatteryTempC >= 43 {
				pressure("audio_only", "battery_temperature_high")
			}
			if !*reading.Charging {
				if *reading.BatteryPercent <= 7 {
					pressure("protected", "battery_critical")
				} else if *reading.BatteryPercent <= 15 {
					pressure("audio_only", "battery_low")
				}
			}
		}
	}
	if g.cfg.CgroupV2 {
		status.CgroupBytes, status.CgroupLimitBytes, status.CgroupCPUQuota = cgroupV2Reading()
		if status.CgroupBytes != nil && status.CgroupLimitBytes != nil {
			fraction := float64(*status.CgroupBytes) / float64(*status.CgroupLimitBytes)
			if fraction >= 0.95 {
				pressure("protected", "cgroup_memory_critical")
			} else if fraction >= 0.85 {
				pressure("audio_only", "cgroup_memory_high")
			}
		}
	}
	prev := g.status()
	if status.Mode == "normal" && prev.Mode != "normal" && prev.Mode != "off" {
		if status.BatteryTempC != nil && *status.BatteryTempC >= 41 || status.BatteryPercent != nil && !*status.Charging && *status.BatteryPercent < 18 {
			g.coolSamples = 0
		} else {
			g.coolSamples++
		}
		if g.coolSamples < 2 {
			status.Mode = prev.Mode
			status.Reasons = append(status.Reasons, "recovery_hold")
		}
	} else {
		g.coolSamples = 0
	}
	if status.Mode == "audio_only" && prev.Mode == "protected" && !status.TelemetryFresh && g.cfg.TelemetryFile != "" {
		status.Mode = "protected"
		status.Reasons = append(status.Reasons, "recovery_hold")
	}
	g.current.Store(&status)
	return status.Mode != prev.Mode
}

func (g *nodeGuard) run(ctx context.Context, onChange func()) {
	if g.cfg.TelemetryFile == "" && !g.cfg.CgroupV2 {
		return
	}
	tick := time.NewTicker(guardSamples)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if g.sample(now) {
				onChange()
			}
		}
	}
}

func guardConfig() (DeviceGuardConfig, error) {
	value := envDefault("NOVABASE_CALLS_CGROUP_GUARD", "0")
	if value != "1" && value != "0" {
		return DeviceGuardConfig{}, fmt.Errorf("NOVABASE_CALLS_CGROUP_GUARD must be 0 or 1")
	}
	file := os.Getenv("NOVABASE_CALLS_DEVICE_GUARD_FILE")
	if file != "" && !filepath.IsAbs(file) {
		return DeviceGuardConfig{}, errors.New("Calls device guard needs an absolute supervisor report path")
	}
	return DeviceGuardConfig{TelemetryFile: file, CgroupV2: value == "1"}, nil
}
