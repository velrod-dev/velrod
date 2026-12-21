package metrics

import (
	"time"

	"github.com/google/uuid"
)

// summary is the part of the kubelet's Summary API, GET /stats/summary, that Velrod reads: the node's own stats, under
// the kubelet's names (k8s.io/kubelet/pkg/apis/stats/v1alpha1, checked against a 1.37 kubelet on 2026-12-14).
type summary struct {
	Node struct {
		NodeName string `json:"nodeName"`
		CPU      *struct {
			Time                 time.Time `json:"time"`
			UsageCoreNanoSeconds *uint64   `json:"usageCoreNanoSeconds"`
			PSI                  *psiStats `json:"psi"`
		} `json:"cpu"`
		Memory *struct {
			Time            time.Time `json:"time"`
			AvailableBytes  *int64    `json:"availableBytes"`
			WorkingSetBytes *int64    `json:"workingSetBytes"`
			PSI             *psiStats `json:"psi"`
		} `json:"memory"`
		IO *struct {
			Time time.Time `json:"time"`
			PSI  *psiStats `json:"psi"`
		} `json:"io"`
		Network *struct {
			Time       time.Time `json:"time"`
			Interfaces []struct {
				RxBytes  *uint64 `json:"rxBytes"`
				RxErrors *uint64 `json:"rxErrors"`
				TxBytes  *uint64 `json:"txBytes"`
				TxErrors *uint64 `json:"txErrors"`
			} `json:"interfaces"`
		} `json:"network"`
		Fs      *fsStats `json:"fs"`
		Runtime *struct {
			ImageFs *fsStats `json:"imageFs"`
		} `json:"runtime"`
		Rlimit *struct {
			MaxPID  *int32 `json:"maxpid"`
			CurProc *int32 `json:"curproc"`
		} `json:"rlimit"`
		Swap *struct {
			SwapUsageBytes *int64 `json:"swapUsageBytes"`
		} `json:"swap"`
	} `json:"node"`
	// Pods are those the kubelet runs, which it lists a few seconds after it starts
	Pods []struct {
		PodRef struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"podRef"`
		CPU *struct {
			UsageNanoCores *uint64 `json:"usageNanoCores"`
		} `json:"cpu"`
		Memory *struct {
			WorkingSetBytes *int64 `json:"workingSetBytes"`
		} `json:"memory"`
		Network *struct {
			Time       time.Time `json:"time"`
			Interfaces []struct {
				RxBytes *uint64 `json:"rxBytes"`
				TxBytes *uint64 `json:"txBytes"`
			} `json:"interfaces"`
		} `json:"network"`
		// EphemeralStorage is what it holds on the node's disk: its containers' writable layers and logs, and its
		// emptyDir volumes
		EphemeralStorage *struct {
			UsedBytes *int64 `json:"usedBytes"`
		} `json:"ephemeral-storage"`
	} `json:"pods"`
}

// podCounters are a Pod's running totals of bytes it received and sent, over all its interfaces, and the rates they
// gave, which a read that finds the kubelet hasn't read the Pod again since says again.
type podCounters struct {
	received, transmitted counter
	rates                 [2]*float64
}

// pods is what each of the node's Pods uses now: the CPU the kubelet saw over its last stats window, the memory it
// can't free, what it holds on disk, and how fast it received and sent since prev, its totals at the last read. It
// returns its totals now, for the next read's rates.
func (s summary) pods(prev map[PodKey]podCounters) (map[PodKey]podUsage, map[PodKey]podCounters) {
	usage := make(map[PodKey]podUsage, len(s.Pods))
	totals := make(map[PodKey]podCounters, len(s.Pods))
	for _, p := range s.Pods {
		key := PodKey{p.PodRef.Namespace, p.PodRef.Name}
		var u podUsage
		if p.CPU != nil && p.CPU.UsageNanoCores != nil {
			u.cpuCores = new(float64(*p.CPU.UsageNanoCores) / 1e9)
		}
		if p.Memory != nil {
			u.memory = p.Memory.WorkingSetBytes
		}
		if p.EphemeralStorage != nil {
			u.disk = p.EphemeralStorage.UsedBytes
		}
		if p.Network != nil && len(p.Network.Interfaces) > 0 {
			cur := podCounters{received: counter{p.Network.Time, 0, true}, transmitted: counter{p.Network.Time, 0, true}}
			for _, i := range p.Network.Interfaces {
				add(&cur.received, i.RxBytes)
				add(&cur.transmitted, i.TxBytes)
			}
			before := prev[key]
			if before.received.ok && cur.received.at.Equal(before.received.at) {
				// The kubelet refreshes a Pod's network every 10 to 20 seconds, so a read can find the same totals
				cur = before
			} else {
				cur.rates = [2]*float64{cur.received.perSecond(before.received, 1), cur.transmitted.perSecond(before.transmitted, 1)}
			}
			u.received, u.transmitted = cur.rates[0], cur.rates[1]
			totals[key] = cur
		}
		usage[key] = u
	}
	return usage, totals
}

// psiStats is Linux's pressure stall information for a resource; Velrod reads how long some tasks waited, in
// microseconds since boot.
type psiStats struct {
	Some struct {
		Total uint64 `json:"total"`
	} `json:"some"`
}

type fsStats struct {
	CapacityBytes *int64 `json:"capacityBytes"`
	UsedBytes     *int64 `json:"usedBytes"`
}

// counter is a running total at the time the kubelet read it.
type counter struct {
	at    time.Time
	total uint64
	ok    bool
}

// rateWindow is the longest span Velrod averages a rate over: after a longer gap, as when the worker was down, the
// read after it has none, rather than one that hides what happened in the gap
const rateWindow = 4 * Interval

// perSecond is how fast c grew since prev, divided by unit, or nil when either is missing, the gap between them is
// longer than rateWindow, or c went back, as a counter does when the node restarts.
func (c counter) perSecond(prev counter, unit float64) *float64 {
	elapsed := c.at.Sub(prev.at)
	if !c.ok || !prev.ok || elapsed <= 0 || elapsed > rateWindow || c.total < prev.total {
		return nil
	}
	v := float64(c.total-prev.total) / unit / elapsed.Seconds()
	return &v
}

// counters are a node's running totals at one read, which the next read turns into rates.
type counters struct {
	cpu, received, transmitted, errors      counter
	cpuPressure, memoryPressure, ioPressure counter
}

func (s summary) counters() counters {
	var c counters
	n := s.Node
	if n.CPU != nil {
		if n.CPU.UsageCoreNanoSeconds != nil {
			c.cpu = counter{n.CPU.Time, *n.CPU.UsageCoreNanoSeconds, true}
		}
		c.cpuPressure = pressure(n.CPU.Time, n.CPU.PSI)
	}
	if n.Memory != nil {
		c.memoryPressure = pressure(n.Memory.Time, n.Memory.PSI)
	}
	if n.IO != nil {
		c.ioPressure = pressure(n.IO.Time, n.IO.PSI)
	}
	if n.Network != nil && len(n.Network.Interfaces) > 0 {
		c.received, c.transmitted, c.errors = counter{n.Network.Time, 0, true}, counter{n.Network.Time, 0, true}, counter{n.Network.Time, 0, true}
		for _, i := range n.Network.Interfaces {
			add(&c.received, i.RxBytes)
			add(&c.transmitted, i.TxBytes)
			add(&c.errors, i.RxErrors)
			add(&c.errors, i.TxErrors)
		}
	}
	return c
}

func pressure(at time.Time, psi *psiStats) counter {
	if psi == nil {
		return counter{}
	}
	return counter{at, psi.Some.Total, true}
}

// add adds v to c, which a missing v leaves unknown.
func add(c *counter, v *uint64) {
	if v == nil {
		c.ok = false
		return
	}
	c.total += *v
}

// sample is what the summary says of the node at, with rates since the read that gave prev.
func (s summary) sample(nodeID uuid.UUID, at time.Time, prev counters) (Sample, counters) {
	cur := s.counters()
	n := s.Node
	sm := Sample{
		NodeID:          nodeID,
		At:              at,
		CPUCores:        cur.cpu.perSecond(prev.cpu, 1e9),
		NetworkReceive:  cur.received.perSecond(prev.received, 1),
		NetworkTransmit: cur.transmitted.perSecond(prev.transmitted, 1),
		NetworkErrors:   cur.errors.perSecond(prev.errors, 1),
		CPUPressure:     cur.cpuPressure.perSecond(prev.cpuPressure, 1e6),
		MemoryPressure:  cur.memoryPressure.perSecond(prev.memoryPressure, 1e6),
		IOPressure:      cur.ioPressure.perSecond(prev.ioPressure, 1e6),
	}
	if n.Memory != nil {
		sm.MemoryWorkingSet, sm.MemoryAvailable = n.Memory.WorkingSetBytes, n.Memory.AvailableBytes
	}
	if n.Swap != nil {
		sm.SwapUsed = n.Swap.SwapUsageBytes
	}
	if n.Fs != nil {
		sm.FilesystemUsed, sm.FilesystemCapacity = n.Fs.UsedBytes, n.Fs.CapacityBytes
	}
	if n.Runtime != nil && n.Runtime.ImageFs != nil {
		sm.ImageFilesystemUsed, sm.ImageFilesystemCapacity = n.Runtime.ImageFs.UsedBytes, n.Runtime.ImageFs.CapacityBytes
	}
	if n.Rlimit != nil {
		sm.Processes, sm.ProcessesMax = n.Rlimit.CurProc, n.Rlimit.MaxPID
	}
	return sm, cur
}
