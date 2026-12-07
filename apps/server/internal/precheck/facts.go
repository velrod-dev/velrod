package precheck

import (
	"bufio"
	"bytes"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// facts is what probe.sh found on a node.
type facts struct {
	now                                         int64
	osID, osLike, osVersion, osCodename, osName string
	apt, systemd                                bool
	glibc, virt, arch, kernel, cgroupFS         string

	cpus   int
	memKB  int64
	swapKB int64
	// swaps are the swap devices and files that are on
	swaps     []string
	disk      disk
	hostname  string
	machineID string
	// productUUID is empty where the firmware doesn't provide one, as on some ARM boards
	productUUID string
	macs        []nic

	addrs        []ifaddr
	routes       []netip.Prefix
	defaultRoute bool
	defaultSrc   netip.Addr
	tcp, udp     []listener

	// modules are available, loaded are loaded now, and bootModules load at boot or are built in
	modules, loaded, bootModules map[string]bool
	// fstabSwap is whether /etc/fstab turns swap on at boot
	fstabSwap bool
	// sysctl holds kernel parameters now, and sysctlBoot what systemd-sysctl sets them to at boot; empty if unknown
	sysctl, sysctlBoot map[string]string
	kconfigSource      string
	kconfig            map[string]bool
	k8sFiles           []string
	packages           map[string]string
	sockets            []string
	dpkgBroken         bool
	firewalls          []string
	// held are those of packages apt-mark holds
	held map[string]bool
	// ntp says whether the clock is synchronized, ntpOn whether time sync is turned on, and canNTP
	// whether a time sync service is installed to turn on; each is yes or no
	ntp, ntpOn, canNTP string
	// hostKeys are the SSH server's public host keys, each its type and key
	hostKeys []string
	reach    map[string]string
	// lookup is how long each host took to look up
	lookup map[string]time.Duration
}

type disk struct {
	sizeKB, availKB int64
	mount           string
}

type nic struct {
	name, mac string
}

type ifaddr struct {
	iface   string
	prefix  netip.Prefix
	dynamic bool
}

type listener struct {
	port    int
	process string
}

// parseFacts reads probe.sh's key=value lines; lines it doesn't know are skipped.
func parseFacts(out []byte) facts {
	f := facts{
		modules:     map[string]bool{},
		loaded:      map[string]bool{},
		bootModules: map[string]bool{},
		sysctl:      map[string]string{},
		sysctlBoot:  map[string]string{},
		kconfig:     map[string]bool{},
		packages:    map[string]string{},
		held:        map[string]bool{},
		reach:       map[string]string{},
		lookup:      map[string]time.Duration{},
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		fields := strings.Fields(value)
		switch key {
		case "now":
			f.now, _ = strconv.ParseInt(value, 10, 64)
		case "os.id":
			f.osID = value
		case "os.like":
			f.osLike = value
		case "os.version":
			f.osVersion = value
		case "os.codename":
			f.osCodename = value
		case "os.name":
			f.osName = value
		case "apt":
			f.apt = true
		case "systemd":
			f.systemd = true
		case "glibc":
			f.glibc = value
		case "virt":
			f.virt = value
		case "arch":
			f.arch = value
		case "kernel":
			f.kernel = value
		case "cgroupfs":
			f.cgroupFS = value
		case "cpus":
			f.cpus, _ = strconv.Atoi(value)
		case "memkb":
			f.memKB, _ = strconv.ParseInt(value, 10, 64)
		case "swap":
			if len(fields) == 2 {
				size, _ := strconv.ParseInt(fields[1], 10, 64)
				f.swapKB += size
				f.swaps = append(f.swaps, fields[0])
			}
		case "disk":
			if len(fields) == 3 {
				f.disk.sizeKB, _ = strconv.ParseInt(fields[0], 10, 64)
				f.disk.availKB, _ = strconv.ParseInt(fields[1], 10, 64)
				f.disk.mount = fields[2]
			}
		case "hostname":
			f.hostname = value
		case "machineid":
			f.machineID = value
		case "productuuid":
			f.productUUID = strings.ToLower(value)
		case "mac":
			if len(fields) == 2 {
				f.macs = append(f.macs, nic{name: fields[0], mac: strings.ToLower(fields[1])})
			}
		case "addr":
			if len(fields) >= 2 {
				if p, err := netip.ParsePrefix(fields[1]); err == nil {
					f.addrs = append(f.addrs, ifaddr{iface: fields[0], prefix: p, dynamic: len(fields) > 2 && fields[2] == "dynamic"})
				}
			}
		case "route":
			f.parseRoute(fields)
		case "defaultsrc":
			f.defaultSrc, _ = netip.ParseAddr(value)
		case "tcp":
			if l, ok := parseListener(fields); ok {
				f.tcp = append(f.tcp, l)
			}
		case "udp":
			if l, ok := parseListener(fields); ok {
				f.udp = append(f.udp, l)
			}
		case "module":
			f.modules[value] = true
		case "loaded":
			f.loaded[value] = true
		case "bootmodule":
			f.bootModules[value] = true
		case "fstabswap":
			f.fstabSwap = true
		case "sysctl", "sysctlboot":
			// The value may be empty: a parameter that doesn't exist, or isn't set at boot
			name, v, _ := strings.Cut(value, " ")
			if key == "sysctl" {
				f.sysctl[name] = v
			} else {
				f.sysctlBoot[name] = v
			}
		case "kconfig.source":
			f.kconfigSource = value
		case "kconfig":
			// CONFIG_BPF=y; built in (y) or a module (m) both count
			name, setting, _ := strings.Cut(value, "=")
			if setting == "y" || setting == "m" {
				f.kconfig[strings.TrimPrefix(name, "CONFIG_")] = true
			}
		case "k8sfile":
			f.k8sFiles = append(f.k8sFiles, value)
		case "package":
			if len(fields) == 2 {
				f.packages[fields[0]] = fields[1]
			}
		case "held":
			f.held[value] = true
		case "socket":
			f.sockets = append(f.sockets, value)
		case "dpkg":
			f.dpkgBroken = true
		case "firewall":
			f.firewalls = append(f.firewalls, value)
		case "ntp":
			f.ntp = value
		case "ntpon":
			f.ntpOn = value
		case "canntp":
			f.canNTP = value
		case "hostkey":
			if len(fields) == 2 {
				f.hostKeys = append(f.hostKeys, fields[0]+" "+fields[1])
			}
		case "reach":
			if len(fields) == 3 {
				f.reach[fields[0]] = fields[1]
				if ms, err := strconv.ParseInt(fields[2], 10, 64); err == nil {
					f.lookup[fields[0]] = time.Duration(ms) * time.Millisecond
				}
			}
		}
	}
	return f
}

// parseRoute reads a line of ip route, like "10.0.0.0/24 dev eth0 proto kernel scope link src 10.0.0.5".
func (f *facts) parseRoute(fields []string) {
	if len(fields) == 0 {
		return
	}
	if fields[0] == "default" {
		f.defaultRoute = true
		return
	}
	// A host route has no prefix length
	if p, err := netip.ParsePrefix(fields[0]); err == nil {
		f.routes = append(f.routes, p)
	} else if a, err := netip.ParseAddr(fields[0]); err == nil {
		f.routes = append(f.routes, netip.PrefixFrom(a, a.BitLen()))
	}
}

// parseListener reads a socket from ss, like `0.0.0.0:22 users:(("sshd",pid=1,fd=3))`.
func parseListener(fields []string) (listener, bool) {
	if len(fields) == 0 {
		return listener{}, false
	}
	i := strings.LastIndex(fields[0], ":")
	port, err := strconv.Atoi(fields[0][i+1:])
	if i < 0 || err != nil {
		return listener{}, false
	}
	l := listener{port: port}
	if len(fields) > 1 {
		if _, rest, ok := strings.Cut(fields[1], `(("`); ok {
			l.process, _, _ = strings.Cut(rest, `"`)
		}
	}
	return l, true
}
