package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var osReleaseFile = "/host/os-release"

type HostInfo struct {
	OS    string `json:"os"`
	CPU   string `json:"cpu"`
	Cores int    `json:"cores"`
}

func readHostInfo() (info HostInfo) {
	if data, err := os.ReadFile(hostPath(osReleaseFile, "/etc/os-release")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				info.OS = strings.Trim(v, `"`)
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(procDir, "cpuinfo")); err == nil {
		board := ""
		for _, line := range strings.Split(string(data), "\n") {
			key, v, _ := strings.Cut(line, ":")
			switch strings.TrimSpace(key) {
			case "processor":
				info.Cores++
			case "model name":
				info.CPU = strings.TrimSpace(v)
			case "Model":
				board = strings.TrimSpace(v)
			}
		}
		if board != "" {
			info.CPU = board
		}
	}
	return
}

var wholeDisk = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|xvd[a-z]+|nvme\d+n\d+|mmcblk\d+)$`)

func readDisk() (read, write uint64, ok bool) {
	data, err := os.ReadFile(filepath.Join(procDir, "diskstats"))
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 10 || !wholeDisk.MatchString(f[2]) {
			continue
		}
		r, err1 := strconv.ParseUint(f[5], 10, 64)
		w, err2 := strconv.ParseUint(f[9], 10, 64)
		if err1 == nil && err2 == nil {
			read, write, ok = read+r*512, write+w*512, true
		}
	}
	return
}
