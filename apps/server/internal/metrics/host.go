package metrics

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

//go:embed host.sh
var hostScript string

// rebootSlack is how far apart two reads may put the node's boot time and still mean the same boot: the kernel works
// it out from the clock, which time sync moves
const rebootSlack = time.Minute

// Paths under which df's mounts are a container's or a Pod's, rather than the node's own
var podMountPaths = []string{"/var/lib/kubelet/", "/var/lib/containerd/", "/var/lib/containers/", "/var/lib/docker/", "/run/", "/snap/"}

// host is what Velrod read of the node itself at once: running totals, which the next read turns into rates, and
// what the node has now.
type host struct {
	// uptime is how long since the node booted, at booted, which rates are timed by
	uptime time.Duration
	booted time.Time
	load   *float64
	// cpu is every core's time together, and cores each core's, in the kernel's ticks
	cpu   cpuTicks
	cores []cpuTicks
	disks map[string]diskTotals
	// drops are the packets the physical network interfaces dropped, when it could read them
	drops       *uint64
	filesystems []Filesystem
	// avx is whether its CPU has AVX, nil for one that isn't x86
	avx *bool
}

// cpuTicks is the time a core, or all of them, spent idle, waiting for I/O and given to other virtual machines, and in
// all, as /proc/stat counts it.
type cpuTicks struct {
	idle, iowait, steal, total uint64
}

// diskTotals are a disk's running totals, as /proc/diskstats counts them: operations, 512-byte sectors, and the
// milliseconds it had I/O under way.
type diskTotals struct {
	reads, sectorsRead, writes, sectorsWritten, busyMs uint64
}

// readHost runs host.sh as the login's own user.
func (l *link) readHost(ctx context.Context) (host, error) {
	out, err := l.login.Run(ctx, "bash -c "+remote.Quote(hostScript), nil)
	if err != nil || out.ExitCode != 0 {
		return host{}, remote.Err(err, out)
	}
	return parseHost(string(out.Stdout))
}

func parseHost(out string) (host, error) {
	s := remote.Sections(out)
	var h host
	uptime, _, _ := strings.Cut(strings.TrimSpace(s["uptime"]), " ")
	seconds, err := strconv.ParseFloat(uptime, 64)
	if err != nil || seconds <= 0 {
		return host{}, fmt.Errorf("/proc/uptime says nothing Velrod can read: %q", strings.TrimSpace(s["uptime"]))
	}
	h.uptime = time.Duration(seconds * float64(time.Second))
	if f := strings.Fields(s["loadavg"]); len(f) > 0 {
		if load, err := strconv.ParseFloat(f[0], 64); err == nil {
			h.load = &load
		}
	}
	if err := h.parseStat(s["stat"]); err != nil {
		return host{}, err
	}
	h.disks = parseDisks(s["diskstats"], strings.Fields(s["disks"]))
	h.drops = parseDrops(s["netdev"], strings.Fields(s["interfaces"]))
	h.filesystems = parseFilesystems(s["filesystems"])
	if flags := strings.Fields(s["cpuflags"]); len(flags) > 0 {
		h.avx = new(slices.Contains(flags, "avx"))
	}
	return h, nil
}

// parseStat reads /proc/stat's CPU lines and boot time.
func (h *host) parseStat(stat string) error {
	for line := range strings.Lines(stat) {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && f[0] == "btime":
			if at, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				h.booted = time.Unix(at, 0)
			}
		case len(f) >= 9 && strings.HasPrefix(f[0], "cpu"):
			// user nice system idle iowait irq softirq steal, then guest time, which user and nice count already
			var v [8]uint64
			for i := range v {
				v[i], _ = strconv.ParseUint(f[i+1], 10, 64)
			}
			t := cpuTicks{idle: v[3], iowait: v[4], steal: v[7]}
			for _, x := range v {
				t.total += x
			}
			if f[0] == "cpu" {
				h.cpu = t
			} else {
				h.cores = append(h.cores, t)
			}
		}
	}
	if h.cpu.total == 0 || len(h.cores) == 0 || h.booted.IsZero() {
		return errors.New("/proc/stat says nothing Velrod can read of the CPU")
	}
	return nil
}

// parseDisks reads /proc/diskstats's totals for disks.
func parseDisks(diskstats string, disks []string) map[string]diskTotals {
	totals := map[string]diskTotals{}
	for line := range strings.Lines(diskstats) {
		// major minor name, then reads, merged, sectors, ms reading, writes, merged, sectors, ms writing, in flight, ms busy
		f := strings.Fields(line)
		if len(f) < 13 || !slices.Contains(disks, f[2]) {
			continue
		}
		var v [10]uint64
		for i := range v {
			v[i], _ = strconv.ParseUint(f[i+3], 10, 64)
		}
		totals[f[2]] = diskTotals{reads: v[0], sectorsRead: v[2], writes: v[4], sectorsWritten: v[6], busyMs: v[9]}
	}
	return totals
}

// parseDrops sums the packets interfaces dropped, received and sent, from /proc/net/dev.
func parseDrops(netdev string, interfaces []string) *uint64 {
	var drops uint64
	found := false
	for line := range strings.Lines(netdev) {
		name, counts, ok := strings.Cut(line, ":")
		f := strings.Fields(counts)
		if !ok || !slices.Contains(interfaces, strings.TrimSpace(name)) || len(f) < 12 {
			continue
		}
		// Received bytes, packets, errors, drops, and four more, then sent the same
		rx, err1 := strconv.ParseUint(f[3], 10, 64)
		tx, err2 := strconv.ParseUint(f[11], 10, 64)
		if err1 != nil || err2 != nil {
			return nil
		}
		drops += rx + tx
		found = true
	}
	if !found {
		return nil
	}
	return &drops
}

// parseFilesystems reads df's table, leaving out mounts of containers and Pods, and mounts of a filesystem it listed
// already. It returns nil when df printed no table, as when it gave up.
func parseFilesystems(df string) []Filesystem {
	lines := strings.Split(strings.TrimRight(df, "\n"), "\n")
	if len(lines) == 0 || !strings.HasPrefix(lines[0], "Filesystem") {
		return nil
	}
	list := []Filesystem{}
	seen := map[string]bool{}
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) < 7 {
			continue
		}
		fs := Filesystem{Device: f[0], Type: f[1], Path: strings.Join(f[6:], " ")}
		fs.Size, _ = strconv.ParseInt(f[2], 10, 64)
		fs.Used, _ = strconv.ParseInt(f[3], 10, 64)
		fs.Inodes, _ = strconv.ParseInt(f[4], 10, 64)
		fs.InodesUsed, _ = strconv.ParseInt(f[5], 10, 64)
		if fs.Size <= 0 || seen[fs.Device] || slices.ContainsFunc(podMountPaths, func(p string) bool { return strings.HasPrefix(fs.Path, p) }) {
			continue
		}
		seen[fs.Device] = true
		list = append(list, fs)
	}
	slices.SortFunc(list, func(a, b Filesystem) int { return strings.Compare(a.Path, b.Path) })
	return list
}

// addTo puts what the node read of itself in s, with rates since prev: none when prev is from another boot, or too
// long ago.
func (h host) addTo(s *Sample, prev host) {
	s.Load = h.load
	elapsed := (h.uptime - prev.uptime).Seconds()
	if prev.uptime == 0 || elapsed <= 0 || elapsed > rateWindow.Seconds() || h.booted.Sub(prev.booted).Abs() > rebootSlack {
		return
	}
	if d, ok := h.cpu.since(prev.cpu); ok {
		cores := float64(len(h.cores))
		s.CPUIOWait = new(float64(d.iowait) / float64(d.total) * cores)
		s.CPUSteal = new(float64(d.steal) / float64(d.total) * cores)
	}
	if len(h.cores) == len(prev.cores) {
		busiest, ok := 0.0, true
		for i, c := range h.cores {
			d, valid := c.since(prev.cores[i])
			ok = ok && valid
			busiest = max(busiest, 1-float64(d.idle+d.iowait)/float64(d.total))
		}
		if ok {
			s.CPUBusiestCore = &busiest
		}
	}
	if len(h.disks) > 0 {
		var sum diskTotals
		busiest, ok := 0.0, true
		for name, cur := range h.disks {
			p, had := prev.disks[name]
			d, valid := cur.since(p)
			if !had || !valid {
				ok = false
				break
			}
			sum.reads, sum.sectorsRead, sum.writes, sum.sectorsWritten = sum.reads+d.reads, sum.sectorsRead+d.sectorsRead, sum.writes+d.writes, sum.sectorsWritten+d.sectorsWritten
			busiest = max(busiest, min(float64(d.busyMs)/1000/elapsed, 1))
		}
		if ok {
			s.DiskRead, s.DiskWritten = new(float64(sum.sectorsRead)*512/elapsed), new(float64(sum.sectorsWritten)*512/elapsed)
			s.DiskReads, s.DiskWrites = new(float64(sum.reads)/elapsed), new(float64(sum.writes)/elapsed)
			s.DiskBusy = &busiest
		}
	}
	if h.drops != nil && prev.drops != nil && *h.drops >= *prev.drops {
		s.NetworkDrops = new(float64(*h.drops-*prev.drops) / elapsed)
	}
}

// since is the ticks between prev and t, and false when there were none, or the counts went back.
func (t cpuTicks) since(prev cpuTicks) (cpuTicks, bool) {
	if t.idle < prev.idle || t.iowait < prev.iowait || t.steal < prev.steal || t.total <= prev.total {
		return cpuTicks{}, false
	}
	return cpuTicks{t.idle - prev.idle, t.iowait - prev.iowait, t.steal - prev.steal, t.total - prev.total}, true
}

// since is the totals between prev and t, and false when they went back.
func (t diskTotals) since(prev diskTotals) (diskTotals, bool) {
	if t.reads < prev.reads || t.sectorsRead < prev.sectorsRead || t.writes < prev.writes || t.sectorsWritten < prev.sectorsWritten || t.busyMs < prev.busyMs {
		return diskTotals{}, false
	}
	return diskTotals{t.reads - prev.reads, t.sectorsRead - prev.sectorsRead, t.writes - prev.writes, t.sectorsWritten - prev.sectorsWritten, t.busyMs - prev.busyMs}, true
}
