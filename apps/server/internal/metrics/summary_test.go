package metrics

import (
	"encoding/json"
	"math"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

// readSummary reads a Summary a 1.37 kubelet in the lab gave, on 2026-12-14.
func readSummary(t *testing.T, name string) summary {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var s summary
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// later is s read d later, with its running totals grown by the given amounts.
func later(s summary, d time.Duration, cpuNanos, rx, tx, cpuStall, ioStall uint64) summary {
	b, _ := json.Marshal(s)
	var l summary
	_ = json.Unmarshal(b, &l)
	l.Node.CPU.Time = l.Node.CPU.Time.Add(d)
	*l.Node.CPU.UsageCoreNanoSeconds += cpuNanos
	l.Node.CPU.PSI.Some.Total += cpuStall
	l.Node.Memory.Time = l.Node.Memory.Time.Add(d)
	l.Node.IO.Time = l.Node.IO.Time.Add(d)
	l.Node.IO.PSI.Some.Total += ioStall
	l.Node.Network.Time = l.Node.Network.Time.Add(d)
	*l.Node.Network.Interfaces[0].RxBytes += rx
	*l.Node.Network.Interfaces[0].TxBytes += tx
	return l
}

// near is whether got is want, but for rounding, relative to want's size.
func near(got *float64, want float64) bool {
	return got != nil && math.Abs(*got-want) < 1e-9*max(1, math.Abs(want))
}

func TestSampleFirstReadHasNoRates(t *testing.T) {
	s := readSummary(t, "summary-worker-1.json")
	id, at := uuid.New(), time.Now()
	sm, cur := s.sample(id, at, counters{})

	if sm.NodeID != id || !sm.At.Equal(at) {
		t.Errorf("sample of %v at %v", sm.NodeID, sm.At)
	}
	if sm.CPUCores != nil || sm.NetworkReceive != nil || sm.CPUPressure != nil || sm.IOPressure != nil {
		t.Errorf("first read has rates: %+v", sm)
	}
	// The kubelet's gauges, as the lab's worker gave them
	if *sm.MemoryWorkingSet != 265535488 || *sm.MemoryAvailable != 2329858048 || *sm.FilesystemUsed != 2024398848 ||
		*sm.FilesystemCapacity != 20922114048 || *sm.ImageFilesystemUsed != 333873152 || *sm.Processes != 186 ||
		*sm.ProcessesMax != 19598 || *sm.SwapUsed != 0 {
		t.Errorf("gauges %+v", sm)
	}
	if !cur.cpu.ok || cur.cpu.total != 4437256000 || !cur.received.ok || cur.received.total != 206252 {
		t.Errorf("counters %+v", cur)
	}
}

func TestSampleRatesSinceTheReadBefore(t *testing.T) {
	first := readSummary(t, "summary-worker-1.json")
	_, prev := first.sample(uuid.New(), time.Now(), counters{})

	// 15 seconds on: 3 cores' worth of time, 1.5 MB in and 0.3 MB out, 1.5 s of CPU stall and 3 s of I/O stall
	second := later(first, 15*time.Second, 45e9, 1_500_000, 300_000, 1_500_000, 3_000_000)
	sm, _ := second.sample(uuid.New(), time.Now(), prev)
	if !near(sm.CPUCores, 3) || !near(sm.NetworkReceive, 100_000) || !near(sm.NetworkTransmit, 20_000) || !near(sm.NetworkErrors, 0) {
		t.Errorf("rates %v %v %v %v", sm.CPUCores, sm.NetworkReceive, sm.NetworkTransmit, sm.NetworkErrors)
	}
	if !near(sm.CPUPressure, 0.1) || !near(sm.IOPressure, 0.2) || !near(sm.MemoryPressure, 0) {
		t.Errorf("pressure %v %v %v", sm.CPUPressure, sm.MemoryPressure, sm.IOPressure)
	}
}

func TestSampleDropsRatesAcrossGapsAndRestarts(t *testing.T) {
	first := readSummary(t, "summary-worker-1.json")
	_, prev := first.sample(uuid.New(), time.Now(), counters{})

	// After a long gap, an average would hide what happened in it
	gap, _ := later(first, rateWindow+time.Second, 1e9, 1, 1, 1, 1).sample(uuid.New(), time.Now(), prev)
	if gap.CPUCores != nil || gap.NetworkReceive != nil || gap.IOPressure != nil {
		t.Errorf("rates across a gap: %+v", gap)
	}

	// The node restarted, so its totals started again from less
	restarted := later(first, 15*time.Second, 0, 0, 0, 0, 0)
	*restarted.Node.CPU.UsageCoreNanoSeconds = 1000
	*restarted.Node.Network.Interfaces[0].RxBytes = 10
	sm, _ := restarted.sample(uuid.New(), time.Now(), prev)
	if sm.CPUCores != nil || sm.NetworkReceive != nil {
		t.Errorf("rates across a restart: %v %v", sm.CPUCores, sm.NetworkReceive)
	}
	if !near(sm.NetworkTransmit, 0) {
		t.Errorf("the counter that didn't go back still has a rate: %v", sm.NetworkTransmit)
	}
}

func TestSampleOfAControlPlaneWithPods(t *testing.T) {
	s := readSummary(t, "summary-cp-1.json")
	if s.Node.NodeName != "cp-1" {
		t.Fatalf("node %q", s.Node.NodeName)
	}
	sm, cur := s.sample(uuid.New(), time.Now(), counters{})
	if sm.MemoryWorkingSet == nil || sm.FilesystemCapacity == nil || !cur.cpuPressure.ok || !cur.memoryPressure.ok || !cur.ioPressure.ok {
		t.Errorf("sample %+v, counters %+v", sm, cur)
	}
}

func TestSampleOfAKubeletWithoutPSI(t *testing.T) {
	s := readSummary(t, "summary-worker-1.json")
	s.Node.CPU.PSI, s.Node.Memory.PSI, s.Node.IO = nil, nil, nil
	s.Node.Network.Interfaces[0].RxErrors = nil
	_, prev := s.sample(uuid.New(), time.Now(), counters{})
	sm, _ := later2(s).sample(uuid.New(), time.Now(), prev)
	if sm.CPUPressure != nil || sm.MemoryPressure != nil || sm.IOPressure != nil {
		t.Errorf("pressure without PSI: %+v", sm)
	}
	if sm.NetworkErrors != nil || sm.NetworkReceive == nil {
		t.Errorf("an interface without its error count: errors %v, received %v", sm.NetworkErrors, sm.NetworkReceive)
	}
}

// later2 is s read 15 seconds later, for a Summary without PSI.
func later2(s summary) summary {
	b, _ := json.Marshal(s)
	var l summary
	_ = json.Unmarshal(b, &l)
	l.Node.CPU.Time = l.Node.CPU.Time.Add(15 * time.Second)
	l.Node.Network.Time = l.Node.Network.Time.Add(15 * time.Second)
	*l.Node.Network.Interfaces[0].RxBytes += 15
	return l
}

// A Pod's network is a rate between two reads, as the node's is, and its disk the ephemeral storage it holds
func TestPodNetworkAndDisk(t *testing.T) {
	s := readSummary(t, "summary-pods-shop.json")
	key := PodKey{"shop-production", "web-85fdb6df5-rnhjm"}
	at := time.Date(2026, 12, 21, 19, 7, 10, 0, time.UTC)

	first, totals := s.pods(nil)
	if u := first[key]; u.received != nil || u.transmitted != nil || u.disk == nil || *u.disk != 774144 {
		t.Errorf("first read: received %v, sent %v, disk %v", u.received, u.transmitted, u.disk)
	}
	if c := totals[key]; c.received.total != 4063634 || c.transmitted.total != 7556491 || !c.received.at.Equal(at) {
		t.Errorf("totals %+v", c)
	}

	// 15 seconds before, 150 KB less in and 300 KB less out
	prev := map[PodKey]podCounters{key: {
		received:    counter{at.Add(-15 * time.Second), 4063634 - 150_000, true},
		transmitted: counter{at.Add(-15 * time.Second), 7556491 - 300_000, true},
	}}
	next, _ := s.pods(prev)
	if u := next[key]; u.received == nil || *u.received != 10_000 || u.transmitted == nil || *u.transmitted != 20_000 {
		t.Errorf("rates: received %v, sent %v", u.received, u.transmitted)
	}

	// A read before the kubelet read the Pod again finds the same totals, and says the last rate again
	_, after := s.pods(prev)
	if again, kept := s.pods(after); again[key].received == nil || *again[key].received != 10_000 || !kept[key].received.at.Equal(at) {
		t.Errorf("same totals again: received %v", again[key].received)
	}

	// A replaced Pod's new totals start lower, which is no rate
	prev[key] = podCounters{received: counter{at.Add(-15 * time.Second), 9_999_999_999, true}, transmitted: counter{at.Add(-15 * time.Second), 9_999_999_999, true}}
	if u, _ := s.pods(prev); u[key].received != nil {
		t.Errorf("a counter that went back gave %v", *u[key].received)
	}
}
