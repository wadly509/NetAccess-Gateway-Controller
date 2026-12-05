package controller

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"netaccess/protocol"
)

// State returns the gateway's state for a heartbeat, from /proc, /sys and
// the disk of dataDir. A value it cannot read stays 0.
func State(dataDir, wanInterface string, activeSessions int) protocol.Heartbeat {
	hb := protocol.Heartbeat{ActiveSessions: activeSessions}
	if f := fields("/proc/uptime"); len(f) > 0 {
		uptime, _ := strconv.ParseFloat(f[0], 64)
		hb.UptimeS = int64(uptime)
	}
	if f := fields("/proc/loadavg"); len(f) > 0 {
		hb.Load1, _ = strconv.ParseFloat(f[0], 64)
	}
	hb.MemFreeMB = memAvailableKB() >> 10
	var fs syscall.Statfs_t
	if syscall.Statfs(dataDir, &fs) == nil {
		hb.DiskFreeMB = int64(fs.Bavail) * int64(fs.Bsize) >> 20
	}
	stats := filepath.Join("/sys/class/net", wanInterface, "statistics")
	hb.WANRxBytes = number(filepath.Join(stats, "rx_bytes"))
	hb.WANTxBytes = number(filepath.Join(stats, "tx_bytes"))
	return hb
}

func fields(path string) []string {
	b, _ := os.ReadFile(path)
	return strings.Fields(string(b))
}

func number(path string) int64 {
	f := fields(path)
	if len(f) == 0 {
		return 0
	}
	n, _ := strconv.ParseInt(f[0], 10, 64)
	return n
}

// memAvailableKB returns the memory available to new programs, in KiB.
func memAvailableKB() int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if rest, ok := strings.CutPrefix(s.Text(), "MemAvailable:"); ok {
			kb, _ := strconv.ParseInt(strings.Fields(rest)[0], 10, 64)
			return kb
		}
	}
	return 0
}
