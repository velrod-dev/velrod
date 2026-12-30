package metrics

import (
	"os"
	"os/exec"
	"reflect"
	"testing"
	"time"
)

// labHost reads what host.sh printed on the lab's worker, a Debian 13 VM with two cores, one disk, vda, and a CD drive,
// sr0: once, then 15.29 seconds later.
func labHost(t *testing.T, name string) host {
	t.Helper()
	out, err := os.ReadFile("testdata/host-worker-1-" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	h, err := parseHost(string(out))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestHostScriptSyntax(t *testing.T) {
	if out, err := exec.Command("bash", "-n", "-c", hostScript).CombinedOutput(); err != nil {
		t.Fatalf("host.sh: %v\n%s", err, out)
	}
}

func TestParseHost(t *testing.T) {
	h := labHost(t, "a")
	if h.uptime != 59582620*time.Millisecond || !h.booted.Equal(time.Unix(1797279532, 0)) || *h.load != 0 || len(h.cores) != 2 {
		t.Errorf("up %v since %v, load %v, %d cores", h.uptime, h.booted, *h.load, len(h.cores))
	}
	// Idle, I/O wait, steal, and all eight kinds of time together
	if want := (cpuTicks{11875850, 333, 1134, 11905274}); h.cpu != want {
		t.Errorf("cpu %+v, want %+v", h.cpu, want)
	}
	if want := (diskTotals{reads: 7974, sectorsRead: 1034911, writes: 3868, sectorsWritten: 422315, busyMs: 2532}); len(h.disks) != 2 || h.disks["vda"] != want {
		t.Errorf("disks %+v", h.disks)
	}
	// enp1s0's, but not flannel.1's, which dropped thousands
	if h.drops == nil || *h.drops != 0 {
		t.Errorf("drops %v", h.drops)
	}
	want := []Filesystem{
		{Path: "/", Device: "/dev/vda1", Type: "ext4", Size: 20922114048, Used: 2058289152, Inodes: 1302528, InodesUsed: 33158},
		{Path: "/boot/efi", Device: "/dev/vda15", Type: "vfat", Size: 129718272, Used: 9322496},
	}
	if !reflect.DeepEqual(h.filesystems, want) {
		t.Errorf("filesystems %+v", h.filesystems)
	}

	// Only x86's cpuinfo has flags, AVX among them or not
	if h.avx != nil {
		t.Errorf("avx %v of a CPU that wasn't read", *h.avx)
	}
	const least = "=== uptime\n59582.62 118758.50\n=== stat\ncpu 1 0 0 9 0 0 0 0 0 0\ncpu0 1 0 0 9 0 0 0 0 0 0\nbtime 1797279532\n=== cpuflags\n"
	for flags, want := range map[string]bool{"flags\t\t: fpu sse4_2 avx avx2\n": true, "flags\t\t: fpu sse4_2 avx512f\n": false} {
		if h, err := parseHost(least + flags); err != nil || h.avx == nil || *h.avx != want {
			t.Errorf("%q: avx %v, %v", flags, h.avx, err)
		}
	}

	for name, out := range map[string]string{
		"no uptime": "=== loadavg\n0.00 0.01 0.00 2/193 37486\n",
		"no CPU":    "=== uptime\n59582.62 118758.50\n=== stat\nbtime 1797279532\n",
	} {
		if _, err := parseHost(out); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestHostRates(t *testing.T) {
	a, b := labHost(t, "a"), labHost(t, "b")
	var s Sample
	b.addTo(&s, a)
	const elapsed = 15.29
	// 3045 ticks over both cores, 1 of them waiting for I/O and 2 stolen; cpu0 was busy for 31 of its 1523
	if !near(s.Load, 0.16) || !near(s.CPUIOWait, 1.0/3045*2) || !near(s.CPUSteal, 2.0/3045*2) || !near(s.CPUBusiestCore, 31.0/1523) {
		t.Errorf("load %v, iowait %v, steal %v, busiest core %v", *s.Load, *s.CPUIOWait, *s.CPUSteal, *s.CPUBusiestCore)
	}
	// vda wrote 888 sectors in 80 operations, and was busy 16 ms; sr0 did nothing
	if !near(s.DiskRead, 0) || !near(s.DiskWritten, 888*512/elapsed) || !near(s.DiskReads, 0) || !near(s.DiskWrites, 80/elapsed) ||
		!near(s.DiskBusy, 0.016/elapsed) || !near(s.NetworkDrops, 0) {
		t.Errorf("disk read %v, written %v, reads %v, writes %v, busy %v, drops %v", *s.DiskRead, *s.DiskWritten, *s.DiskReads,
			*s.DiskWrites, *s.DiskBusy, *s.NetworkDrops)
	}
}

func TestHostRatesStartOver(t *testing.T) {
	a, b := labHost(t, "a"), labHost(t, "b")
	rebooted := a
	rebooted.booted = a.booted.Add(-time.Hour)
	long := a
	long.uptime = b.uptime - 2*rateWindow
	// Time sync moving the clock, which moves the boot time the kernel works out from it, isn't a reboot
	synced := a
	synced.booted = a.booted.Add(2 * time.Second)
	diskBack := a
	diskBack.disks = map[string]diskTotals{"vda": {writes: 1 << 40}, "sr0": {}}

	for name, tc := range map[string]struct {
		prev  host
		rates bool
	}{
		"the first read": {host{}, false}, "after a reboot": {rebooted, false}, "after a long gap": {long, false},
		"after time sync": {synced, true}, "with a disk's totals gone back": {diskBack, true},
	} {
		var s Sample
		b.addTo(&s, tc.prev)
		if !near(s.Load, 0.16) || (s.CPUIOWait != nil) != tc.rates || (s.NetworkDrops != nil) != tc.rates {
			t.Errorf("%s: load %v, iowait %v, drops %v; want rates %v", name, s.Load, s.CPUIOWait, s.NetworkDrops, tc.rates)
		}
		if name == "with a disk's totals gone back" && (s.DiskWritten != nil || s.DiskBusy != nil) {
			t.Errorf("%s: written %v, busy %v", name, *s.DiskWritten, *s.DiskBusy)
		}
	}
}

func TestParseFilesystems(t *testing.T) {
	df := `Filesystem     Type   1B-blocks       Used  Inodes IUsed Mounted on
/dev/sda2      ext4 100000000000 25000000000 6000000 300000 /
/dev/sda1      vfat    535805952    6291456       0      0 /boot/efi
/dev/sdb1      xfs  500000000000 100000000 2000000 1000 /var/lib/containerd
/dev/sdb1      xfs  500000000000 100000000 2000000 1000 /srv/bound again
/dev/sdc       ext4  10000000000  1000000  655360   11 /var/lib/kubelet/pods/7c1e/volumes/kubernetes.io~csi/pvc-1/mount
/dev/sdd1      btrfs 20000000000 3000000000      0      0 /data with spaces
`
	want := []Filesystem{
		{Path: "/", Device: "/dev/sda2", Type: "ext4", Size: 100000000000, Used: 25000000000, Inodes: 6000000, InodesUsed: 300000},
		{Path: "/boot/efi", Device: "/dev/sda1", Type: "vfat", Size: 535805952, Used: 6291456},
		{Path: "/data with spaces", Device: "/dev/sdd1", Type: "btrfs", Size: 20000000000, Used: 3000000000},
		{Path: "/var/lib/containerd", Device: "/dev/sdb1", Type: "xfs", Size: 500000000000, Used: 100000000, Inodes: 2000000, InodesUsed: 1000},
	}
	if got := parseFilesystems(df); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if got := parseFilesystems(""); got != nil {
		t.Errorf("df gave up, got %+v; want none", got)
	}
}
