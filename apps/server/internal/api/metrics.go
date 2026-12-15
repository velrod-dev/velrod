package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/metrics"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
)

// MetricsStore reads what Velrod read of nodes.
type MetricsStore interface {
	Health(ctx context.Context, nodeID uuid.UUID) (metrics.Health, error)
	Series(ctx context.Context, nodeID uuid.UUID, r metrics.Range, now time.Time) (metrics.Series, error)
}

// GetNodeHealth returns what Velrod last found of a node, and whether it reads the node now.
func (s *server) GetNodeHealth(ctx context.Context, req GetNodeHealthRequestObject) (GetNodeHealthResponseObject, error) {
	n, err := s.Nodes.Get(ctx, req.NodeID)
	if errors.Is(err, nodes.ErrNotFound) {
		return GetNodeHealth404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	c, err := s.Clusters.Get(ctx, n.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		// The node went with its cluster since
		return GetNodeHealth404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	h, err := s.Metrics.Health(ctx, n.ID)
	if err != nil {
		return nil, err
	}
	return GetNodeHealth200JSONResponse(toAPINodeHealth(metrics.Collects(c, n), h)), nil
}

func toAPINodeHealth(collected bool, h metrics.Health) NodeHealth {
	out := NodeHealth{Collected: collected, ReadAt: timeOrNil(h.ReadAt), ProblemSince: timeOrNil(h.ProblemSince),
		KubernetesReadAt: timeOrNil(h.KubernetesReadAt), BootedAt: timeOrNil(h.BootedAt)}
	if h.Problem != "" {
		out.Problem = &h.Problem
	}
	if h.Filesystems != nil {
		filesystems := make([]NodeFilesystem, len(h.Filesystems))
		for i, f := range h.Filesystems {
			filesystems[i] = NodeFilesystem{Path: f.Path, Device: f.Device, Type: f.Type, Size: f.Size, Used: f.Used}
			if f.Inodes > 0 {
				filesystems[i].Inodes, filesystems[i].InodesUsed = &f.Inodes, &f.InodesUsed
			}
		}
		out.Filesystems = &filesystems
	}
	if k := h.Kubernetes; k != nil {
		conditions := make([]NodeCondition, len(k.Conditions))
		for i, c := range k.Conditions {
			conditions[i] = NodeCondition{Type: c.Type, Status: NodeConditionStatus(c.Status), Since: c.Since,
				Reason: stringOrNil(c.Reason), Message: stringOrNil(strings.TrimSpace(c.Message))}
		}
		out.Kubernetes = &KubernetesNode{
			Conditions:       conditions,
			Capacity:         toAPIResources(k.Capacity),
			Allocatable:      toAPIResources(k.Allocatable),
			Unschedulable:    k.Unschedulable,
			KubeletVersion:   k.KubeletVersion,
			KernelVersion:    k.KernelVersion,
			OsImage:          k.OSImage,
			ContainerRuntime: k.ContainerRuntime,
			Architecture:     k.Architecture,
		}
	}
	return out
}

func toAPIResources(r metrics.Resources) NodeResources {
	return NodeResources{CPUCores: r.CPUCores, Memory: r.Memory, EphemeralStorage: r.EphemeralStorage, Pods: r.Pods}
}

// GetNodeMetrics returns a node's samples over a range, averaged over its steps.
func (s *server) GetNodeMetrics(ctx context.Context, req GetNodeMetricsRequestObject) (GetNodeMetricsResponseObject, error) {
	r := N1H
	if req.Params.Range != nil {
		r = *req.Params.Range
	}
	if !r.Valid() {
		p := problem(http.StatusBadRequest, "Unknown range", "The range is one of 1h, 6h, 24h, 7d or 30d.")
		return GetNodeMetrics400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	n, err := s.Nodes.Get(ctx, req.NodeID)
	if errors.Is(err, nodes.ErrNotFound) {
		return GetNodeMetrics404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	series, err := s.Metrics.Series(ctx, n.ID, metrics.Range(r), time.Now())
	if err != nil {
		return nil, err
	}
	out := NodeMetrics{Range: r, Step: int(series.Step / time.Second), From: series.From, To: series.To,
		Points: make([]NodeMetricsPoint, len(series.Points))}
	for i, p := range series.Points {
		out.Points[i] = NodeMetricsPoint{
			Time:                    p.At,
			CPUCores:                p.CPUCores,
			CPUCoresPeak:            p.CPUCoresPeak,
			MemoryWorkingSet:        p.MemoryWorkingSet,
			MemoryWorkingSetPeak:    p.MemoryWorkingSetPeak,
			MemoryAvailable:         p.MemoryAvailable,
			SwapUsed:                p.SwapUsed,
			FilesystemUsed:          p.FilesystemUsed,
			FilesystemCapacity:      p.FilesystemCapacity,
			ImageFilesystemUsed:     p.ImageFilesystemUsed,
			ImageFilesystemCapacity: p.ImageFilesystemCapacity,
			NetworkReceive:          p.NetworkReceive,
			NetworkTransmit:         p.NetworkTransmit,
			NetworkErrors:           p.NetworkErrors,
			Processes:               p.Processes,
			ProcessesMax:            p.ProcessesMax,
			CPUPressure:             p.CPUPressure,
			MemoryPressure:          p.MemoryPressure,
			IoPressure:              p.IOPressure,
			Load:                    p.Load,
			CPUIOWait:               p.CPUIOWait,
			CPUSteal:                p.CPUSteal,
			CPUBusiestCore:          p.CPUBusiestCore,
			DiskRead:                p.DiskRead,
			DiskWritten:             p.DiskWritten,
			DiskReads:               p.DiskReads,
			DiskWrites:              p.DiskWrites,
			DiskBusy:                p.DiskBusy,
			NetworkDrops:            p.NetworkDrops,
		}
	}
	return GetNodeMetrics200JSONResponse(out), nil
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func stringOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
