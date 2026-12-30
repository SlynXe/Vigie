package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	unitSuffix = ".service"
	maxUnits   = 100
	unitFresh  = 5 * time.Second
)

var hostCgroup, cgroupDir = "/host/cgroup", "/sys/fs/cgroup"

var unitName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@:\\-]*\.service$`)

var systemUnits = regexp.MustCompile(`^(systemd-.*|dbus.*|cron|anacron|atd|getty@.*|serial-getty@.*|ssh|sshd|ssh@.*|rsyslog|polkit|` +
	`unattended-upgrades|ModemManager|NetworkManager|networkd-dispatcher|wpa_supplicant|udisks2|upower|accounts-daemon|avahi-daemon|` +
	`bluetooth|multipathd|packagekit|snapd.*|irqbalance|qemu-guest-agent|cloud-.*|chrony|chronyd|ntp|ntpsec|lvm2-.*|iscsid|open-iscsi|` +
	`thermald|acpid|smartmontools|smartd|rpcbind|containerd|docker|user@.*|user-runtime-dir@.*|uuidd|open-vm-tools|fwupd|` +
	`power-profiles-daemon|switcheroo-control|rtkit-daemon|colord|serial-.*|console-.*|keyboard-.*|sysstat|apparmor|ufw)\.service$`)

func isUnit(name string) bool {
	return strings.HasSuffix(name, unitSuffix) && unitName.MatchString(name)
}

func isSystemUnit(name string) bool { return isUnit(name) && systemUnits.MatchString(name) }

type unitReading struct {
	at  time.Time
	cpu uint64
}

type unitReader struct {
	sync.Mutex
	prev map[string]unitReading
	last []ServiceUsage
	at   time.Time
}

func cgroupNumber(dir, file, key string) (uint64, bool) {
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return 0, false
	}
	if key == "" {
		v, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		return v, err == nil
	}
	for _, line := range strings.Split(string(data), "\n") {
		if name, value, ok := strings.Cut(line, " "); ok && name == key {
			v, err := strconv.ParseUint(value, 10, 64)
			return v, err == nil
		}
	}
	return 0, false
}

func (u *unitReader) sample(now time.Time) []ServiceUsage {
	u.Lock()
	defer u.Unlock()
	if !u.at.IsZero() && now.Sub(u.at) >= 0 && now.Sub(u.at) < unitFresh {
		return slices.Clone(u.last)
	}
	root := filepath.Join(hostPath(hostCgroup, cgroupDir), "system.slice")
	next, out := map[string]unitReading{}, []ServiceUsage{}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || path == root {
			return nil
		}
		name := d.Name()
		if strings.HasSuffix(name, ".slice") {
			return nil
		}
		if !isUnit(name) || len(out) >= maxUnits {
			return fs.SkipDir
		}
		if pids, ok := cgroupNumber(path, "pids.current", ""); !ok || pids == 0 {
			return fs.SkipDir
		}
		mem, ok := cgroupNumber(path, "memory.current", "")
		if cache, found := cgroupNumber(path, "memory.stat", "inactive_file"); found && cache < mem {
			mem -= cache
		}
		usage := ServiceUsage{Name: name}
		if ok {
			usage.Mem = mem
		}
		if cpu, ok := cgroupNumber(path, "cpu.stat", "usage_usec"); ok {
			if old, seen := u.prev[name]; seen && cpu >= old.cpu {
				if span := now.Sub(old.at).Microseconds(); span > 0 {
					p := 100 * float64(cpu-old.cpu) / (float64(span) * float64(runtime.NumCPU()))
					usage.CPU = &p
				}
			}
			next[name] = unitReading{now, cpu}
		}
		out = append(out, usage)
		return fs.SkipDir
	})
	u.prev, u.last, u.at = next, out, now
	return slices.Clone(out)
}

func (s *Store) systemUnitsShown() bool { return s.Setting("system_services", "0") == "1" }

func (s *Store) keptUsage(list []ServiceUsage) []ServiceUsage {
	if s.systemUnitsShown() {
		return list
	}
	return slices.DeleteFunc(slices.Clone(list), func(c ServiceUsage) bool { return isSystemUnit(c.Name) })
}

func onlyUnits(list []ServiceUsage) []ServiceUsage {
	return slices.DeleteFunc(slices.Clone(list), func(c ServiceUsage) bool { return !isUnit(c.Name) })
}
