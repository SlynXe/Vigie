package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	procDir    = "/proc"
	sysDir     = "/sys"
	hostSysDir = "/host/sys"
)

type Sample struct {
	TS        int64    `json:"t"`
	CPU       float64  `json:"cpu"`
	RAM       float64  `json:"ram"`
	RAMUsed   uint64   `json:"ramUsed"`
	RAMTotal  uint64   `json:"ramTotal"`
	RAMCache  uint64   `json:"ramCache"`
	SwapUsed  uint64   `json:"swapUsed"`
	SwapTotal uint64   `json:"swapTotal"`
	DiskRead  *float64 `json:"diskRead"`
	DiskWrite *float64 `json:"diskWrite"`
	Disk      float64  `json:"disk"`
	DiskUsed  uint64   `json:"diskUsed"`
	DiskTotal uint64   `json:"diskTotal"`
	Temp      *float64 `json:"temp"`
	Load      float64  `json:"load"`
	Load5     float64  `json:"load5"`
	Load15    float64  `json:"load15"`
	Uptime    int64    `json:"uptime"`
	NetRx     *float64 `json:"netRx"`
	NetTx     *float64 `json:"netTx"`
	Battery   *int     `json:"battery"`
	OnBattery bool     `json:"onBattery"`
}

type netBytes struct {
	at     time.Time
	rx, tx uint64
	ok     bool
}

var inContainer = func() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}()

func hostPath(mounted, direct string) string {
	if _, err := os.Stat(mounted); err == nil || inContainer {
		return mounted
	}
	return direct
}

func readNet(now time.Time) (n netBytes) {
	n.at = now
	dirs, _ := filepath.Glob(filepath.Join(hostPath(hostSysDir, sysDir), "class/net/*"))
	for _, d := range dirs {
		name := filepath.Base(d)
		if !strings.HasPrefix(name, "en") && !strings.HasPrefix(name, "eth") && !strings.HasPrefix(name, "wl") && !strings.HasPrefix(name, "ww") {
			continue
		}
		rx, ok1 := readNumber(filepath.Join(d, "statistics/rx_bytes"))
		tx, ok2 := readNumber(filepath.Join(d, "statistics/tx_bytes"))
		if ok1 && ok2 {
			n.rx, n.tx, n.ok = n.rx+uint64(rx), n.tx+uint64(tx), true
		}
	}
	return
}

func readBattery() (*int, bool) {
	dirs, _ := filepath.Glob(filepath.Join(sysDir, "class/power_supply/BAT*"))
	for _, d := range dirs {
		v, ok := readNumber(filepath.Join(d, "capacity"))
		if !ok {
			continue
		}
		status, _ := os.ReadFile(filepath.Join(d, "status"))
		percent := int(v)
		return &percent, strings.TrimSpace(string(status)) == "Discharging"
	}
	return nil, false
}

func readLoad() (one, five, fifteen float64) {
	data, err := os.ReadFile(filepath.Join(procDir, "loadavg"))
	if err != nil {
		return
	}
	f := strings.Fields(string(data))
	if len(f) < 3 {
		return
	}
	one, _ = strconv.ParseFloat(f[0], 64)
	five, _ = strconv.ParseFloat(f[1], 64)
	fifteen, _ = strconv.ParseFloat(f[2], 64)
	return
}

type cpuTimes struct{ idle, total uint64 }

func readCPU() (t cpuTimes) {
	data, err := os.ReadFile(filepath.Join(procDir, "stat"))
	if err != nil {
		return
	}
	line, _, _ := strings.Cut(string(data), "\n")
	f := strings.Fields(line)
	if len(f) < 6 || f[0] != "cpu" {
		return
	}
	for i := 1; i < len(f) && i <= 8; i++ {
		v, _ := strconv.ParseUint(f[i], 10, 64)
		t.total += v
		if i == 4 || i == 5 {
			t.idle += v
		}
	}
	return
}

func cpuPercent(a, b cpuTimes) float64 {
	if b.total <= a.total || b.idle < a.idle {
		return 0
	}
	p := 100 * (1 - float64(b.idle-a.idle)/float64(b.total-a.total))
	return min(max(p, 0), 100)
}

type memory struct{ used, cache, total, swapUsed, swapTotal uint64 }

func readMem() (m memory) {
	data, err := os.ReadFile(filepath.Join(procDir, "meminfo"))
	if err != nil {
		return
	}
	v := map[string]uint64{}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		n, _ := strconv.ParseUint(f[1], 10, 64)
		v[strings.TrimSuffix(f[0], ":")] = n * 1024
	}
	total, avail, free := v["MemTotal"], v["MemAvailable"], v["MemFree"]
	m.total = total
	if total >= avail {
		m.used = total - avail
	}
	if avail >= free {
		m.cache = avail - free
	}
	m.swapTotal = v["SwapTotal"]
	if m.swapTotal >= v["SwapFree"] {
		m.swapUsed = m.swapTotal - v["SwapFree"]
	}
	return
}

func readNumber(path string) (float64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(data))
	if len(f) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(f[0], 64)
	return v, err == nil
}

func readTemp() *float64 {
	dirs, _ := filepath.Glob(filepath.Join(sysDir, "class/hwmon/hwmon*"))
	for _, d := range dirs {
		name, err := os.ReadFile(filepath.Join(d, "name"))
		if err != nil {
			continue
		}
		switch strings.TrimSpace(string(name)) {
		case "coretemp", "k10temp", "zenpower", "cpu_thermal":
			if v, ok := readNumber(filepath.Join(d, "temp1_input")); ok {
				c := v / 1000
				return &c
			}
		}
	}
	if v, ok := readNumber(filepath.Join(sysDir, "class/thermal/thermal_zone0/temp")); ok {
		c := v / 1000
		return &c
	}
	return nil
}

func percent(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return 100 * float64(used) / float64(total)
}

type Metrics struct {
	diskPath string
	mu       sync.RWMutex
	last     Sample
	prev     cpuTimes
	net      netBytes
	disk     netBytes
}

func NewMetrics(diskPath string) *Metrics {
	m := &Metrics{diskPath: diskPath, prev: readCPU(), net: readNet(time.Now())}
	m.sample(time.Now())
	return m
}

func (m *Metrics) Last() Sample {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.last
}

func (m *Metrics) sample(now time.Time) Sample {
	cpu := readCPU()
	s := Sample{TS: now.Unix(), CPU: cpuPercent(m.prev, cpu), Temp: readTemp()}
	m.prev = cpu
	mem := readMem()
	s.RAMUsed, s.RAMTotal, s.RAMCache, s.SwapUsed, s.SwapTotal = mem.used, mem.total, mem.cache, mem.swapUsed, mem.swapTotal
	s.RAM = percent(s.RAMUsed, s.RAMTotal)
	s.DiskUsed, s.DiskTotal = diskUsage(m.diskPath)
	s.Disk = percent(s.DiskUsed, s.DiskTotal)
	s.Load, s.Load5, s.Load15 = readLoad()
	s.Battery, s.OnBattery = readBattery()
	n := readNet(now)
	if sec := n.at.Sub(m.net.at).Seconds(); n.ok && m.net.ok && sec > 0.5 && n.rx >= m.net.rx && n.tx >= m.net.tx {
		rx, tx := float64(n.rx-m.net.rx)/sec, float64(n.tx-m.net.tx)/sec
		s.NetRx, s.NetTx = &rx, &tx
	}
	m.net = n
	d := netBytes{at: now}
	d.rx, d.tx, d.ok = readDisk()
	if sec := d.at.Sub(m.disk.at).Seconds(); d.ok && m.disk.ok && sec > 0.5 && d.rx >= m.disk.rx && d.tx >= m.disk.tx {
		r, w := float64(d.rx-m.disk.rx)/sec, float64(d.tx-m.disk.tx)/sec
		s.DiskRead, s.DiskWrite = &r, &w
	}
	m.disk = d
	up, _ := readNumber(filepath.Join(procDir, "uptime"))
	s.Uptime = int64(up)
	m.mu.Lock()
	m.last = s
	m.mu.Unlock()
	return s
}

func (s Sample) values() []*float64 {
	v := func(x float64) *float64 { return &x }
	var bat *float64
	if s.Battery != nil {
		bat = v(float64(*s.Battery))
	}
	return []*float64{v(s.CPU), v(float64(s.RAMUsed)), v(float64(s.RAMCache)), v(float64(s.SwapUsed)), v(float64(s.DiskUsed)),
		s.DiskRead, s.DiskWrite, s.NetRx, s.NetTx, v(s.Load), v(s.Load5), v(s.Load15), s.Temp, bat}
}

type minuteAverage struct {
	sum []float64
	n   []int
}

func (a *minuteAverage) add(values []*float64) {
	if a.sum == nil {
		a.sum, a.n = make([]float64, len(values)), make([]int, len(values))
	}
	for i, v := range values {
		if v != nil {
			a.sum[i] += *v
			a.n[i]++
		}
	}
}

func (a *minuteAverage) result() []*float64 {
	out := make([]*float64, len(a.sum))
	for i := range out {
		if a.n[i] > 0 {
			v := a.sum[i] / float64(a.n[i])
			out[i] = &v
		}
	}
	return out
}

func (m *Metrics) Run(ctx context.Context, st *Store) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	var avg minuteAverage
	minute := time.Now().Unix() / 60
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s := m.sample(now)
			if cur := now.Unix() / 60; cur != minute && avg.sum != nil {
				if err := st.AddHost(0, minute*60, avg.result()); err != nil {
					log.Print(say("enregistrement des mesures : %v", err))
				}
				minute, avg = cur, minuteAverage{}
			}
			avg.add(s.values())
		}
	}
}
