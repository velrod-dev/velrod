package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// VolumeStore reads volumes and what they held, and queues their deletions.
type VolumeStore interface {
	List(ctx context.Context) ([]volumes.Volume, error)
	History(ctx context.Context, id uuid.UUID, r volumes.Range, now time.Time) (volumes.History, error)
	Delete(ctx context.Context, id uuid.UUID) (volumes.Volume, error)
}

// VolumeKeeper reads where volumes can go in a cluster, and makes them larger there.
type VolumeKeeper interface {
	Options(ctx context.Context, cl clusters.Cluster) (volumes.Options, error)
	Grow(ctx context.Context, clusters volumes.ClusterGetter, id uuid.UUID, size int) (volumes.Volume, error)
}

// ListVolumes returns every project's volumes.
func (s *server) ListVolumes(ctx context.Context, _ ListVolumesRequestObject) (ListVolumesResponseObject, error) {
	list, err := s.Volumes.List(ctx)
	if err != nil {
		return nil, err
	}
	return ListVolumes200JSONResponse{Items: toAPIVolumes(list)}, nil
}

// GetVolumeHistory returns what the volume held over a range, a day unless one is asked for.
func (s *server) GetVolumeHistory(ctx context.Context, req GetVolumeHistoryRequestObject) (GetVolumeHistoryResponseObject, error) {
	r := valueOr(req.Params.Range, VolumeDay)
	h, err := s.Volumes.History(ctx, req.VolumeID, volumes.Range(r), time.Now())
	switch {
	case errors.Is(err, volumes.ErrUnknownRange):
		return GetVolumeHistory400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(
			problem(http.StatusBadRequest, "Unknown range", "The range is one of 1h, 6h, 24h or 7d."))}, nil
	case errors.Is(err, volumes.ErrNotFound):
		return GetVolumeHistory404ApplicationProblemPlusJSONResponse{volumeNotFound()}, nil
	case err != nil:
		return nil, err
	}
	out := VolumeHistory{Range: r, From: h.From, To: h.To, Step: int(h.Step / time.Second), Readings: make([]VolumeReading, len(h.Readings))}
	for i, reading := range h.Readings {
		out.Readings[i] = VolumeReading{Time: reading.At, UsedBytes: reading.Used}
	}
	return GetVolumeHistory200JSONResponse(out), nil
}

// GetVolumeOptions reads where the project's volumes can go.
func (s *server) GetVolumeOptions(ctx context.Context, req GetVolumeOptionsRequestObject) (GetVolumeOptionsResponseObject, error) {
	p, err := s.Projects.Get(ctx, req.ProjectID)
	if errors.Is(err, projects.ErrNotFound) {
		return GetVolumeOptions404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	cl, err := s.Clusters.Get(ctx, p.Environment.ClusterID)
	if err != nil {
		return nil, err
	}
	o, err := s.VolumeKeeper.Options(ctx, cl)
	out := VolumeOptions{Nodes: make([]VolumeNode, len(o.Spots)), StorageClasses: make([]StorageClass, len(o.Classes))}
	if reason, ok := volumeReason(err); ok {
		out.Problem = &reason
	} else if err != nil {
		return nil, err
	}
	for i, spot := range o.Spots {
		out.Nodes[i] = VolumeNode{ID: spot.Node.ID, Name: spot.Node.Name, Problem: omitEmpty(spot.Problem), FreeBytes: omitEmpty(spot.Free), SizeBytes: omitEmpty(spot.Size)}
	}
	for i, c := range o.Classes {
		out.StorageClasses[i] = StorageClass{Name: c.Name, Default: c.Default, Grows: c.Grows}
	}
	return GetVolumeOptions200JSONResponse(out), nil
}

// volumeReason is what an error of a volume's that explains itself says, for the person to act on.
func volumeReason(err error) (string, bool) {
	if e, ok := errors.AsType[*volumes.Error](err); ok {
		return e.Reason, true
	}
	if e, ok := errors.AsType[*kube.LoginError](err); ok {
		return e.Reason, true
	}
	return "", false
}

func volumeOfTemplate() ConflictApplicationProblemPlusJSONResponse {
	return ConflictApplicationProblemPlusJSONResponse(
		problem(http.StatusConflict, "Its volume stays", "The service keeps its data in its volume, so where that's mounted can't change."))
}

// AddVolume gives the service a volume, which its next deploy makes and mounts.
func (s *server) AddVolume(ctx context.Context, req AddVolumeRequestObject) (AddVolumeResponseObject, error) {
	svc, err := s.Services.AddVolume(ctx, req.ServiceID, fromAPINewVolume(*req.Body))
	if p, ok := invalidProblem("Invalid volume", err); ok {
		return AddVolume400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrNotFound):
		return AddVolume404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrDeleting):
		return AddVolume409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case errors.Is(err, services.ErrTemplateVolume):
		return AddVolume409ApplicationProblemPlusJSONResponse{volumeOfTemplate()}, nil
	case err != nil:
		return nil, err
	}
	return AddVolume201JSONResponse(toAPIService(svc)), nil
}

// MountVolume changes where the service mounts one of its volumes, from its next deploy on.
func (s *server) MountVolume(ctx context.Context, req MountVolumeRequestObject) (MountVolumeResponseObject, error) {
	svc, err := s.Services.Mount(ctx, req.ServiceID, req.VolumeID, req.Body.Path)
	if p, ok := invalidProblem("Invalid volume", err); ok {
		return MountVolume400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrNotFound):
		return MountVolume404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrVolumeNotFound):
		return MountVolume404ApplicationProblemPlusJSONResponse{volumeNotFound()}, nil
	case errors.Is(err, services.ErrDeleting):
		return MountVolume409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case errors.Is(err, services.ErrTemplateVolume):
		return MountVolume409ApplicationProblemPlusJSONResponse{volumeOfTemplate()}, nil
	case err != nil:
		return nil, err
	}
	return MountVolume200JSONResponse(toAPIService(svc)), nil
}

// UnmountVolume takes the volume off the service from its next deploy on. The volume stays.
func (s *server) UnmountVolume(ctx context.Context, req UnmountVolumeRequestObject) (UnmountVolumeResponseObject, error) {
	svc, err := s.Services.Unmount(ctx, req.ServiceID, req.VolumeID)
	switch {
	case errors.Is(err, services.ErrNotFound):
		return UnmountVolume404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrVolumeNotFound):
		return UnmountVolume404ApplicationProblemPlusJSONResponse{volumeNotFound()}, nil
	case errors.Is(err, services.ErrDeleting):
		return UnmountVolume409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case errors.Is(err, services.ErrTemplateVolume):
		return UnmountVolume409ApplicationProblemPlusJSONResponse{volumeOfTemplate()}, nil
	case err != nil:
		return nil, err
	}
	return UnmountVolume200JSONResponse(toAPIService(svc)), nil
}

// MoveVolumes has the service's next deploy move its volumes to another node.
func (s *server) MoveVolumes(ctx context.Context, req MoveVolumesRequestObject) (MoveVolumesResponseObject, error) {
	svc, err := s.Services.MoveVolumes(ctx, req.ServiceID, req.Body.NodeID)
	if p, ok := invalidProblem("Invalid node", err); ok {
		return MoveVolumes400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrNotFound):
		return MoveVolumes404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrDeleting):
		return MoveVolumes409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case errors.Is(err, volumes.ErrNotOnNode):
		return MoveVolumes409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "Nothing to move", "None of the service's volumes is on a node's disk."))}, nil
	case err != nil:
		return nil, err
	}
	return MoveVolumes200JSONResponse(toAPIService(svc)), nil
}

// GrowVolume makes a storage class's disk larger.
func (s *server) GrowVolume(ctx context.Context, req GrowVolumeRequestObject) (GrowVolumeResponseObject, error) {
	v, err := s.VolumeKeeper.Grow(ctx, s.Clusters, req.VolumeID, req.Body.SizeGiB)
	if reason, ok := volumeReason(err); ok {
		p := problem(http.StatusUnprocessableEntity, "The volume is as it was", reason)
		return GrowVolume422ApplicationProblemPlusJSONResponse{ClusterUnchangedApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, volumes.ErrNotFound):
		return GrowVolume404ApplicationProblemPlusJSONResponse{volumeNotFound()}, nil
	case errors.Is(err, volumes.ErrDeleting):
		return GrowVolume409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "Being deleted", "The volume is being deleted, so it can't change."))}, nil
	case errors.Is(err, volumes.ErrNoSize):
		return GrowVolume409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "No size of its own", "The volume is a folder on a node, which takes what it needs of the node's disk."))}, nil
	case err != nil:
		return nil, err
	}
	return GrowVolume200JSONResponse(toAPIVolume(v)), nil
}

// DeleteVolume queues the deletion of the volume with everything in it.
func (s *server) DeleteVolume(ctx context.Context, req DeleteVolumeRequestObject) (DeleteVolumeResponseObject, error) {
	v, err := s.Volumes.Delete(ctx, req.VolumeID)
	switch {
	case errors.Is(err, volumes.ErrNotFound):
		return DeleteVolume404ApplicationProblemPlusJSONResponse{volumeNotFound()}, nil
	case errors.Is(err, volumes.ErrMounted):
		return DeleteVolume409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, "In use",
			"Its service mounts it, or did when it was last deployed. Detach it and deploy that first, or delete the service."))}, nil
	case err != nil:
		return nil, err
	}
	return DeleteVolume202JSONResponse(toAPIVolume(v)), nil
}

func volumeNotFound() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Volume not found", "The volume doesn't exist. It may have been deleted."))
}

func fromAPINewVolume(n NewVolume) volumes.New {
	return volumes.New{Path: n.Path, Kept: n.VolumeID, Node: n.NodeID, Class: valueOr(n.StorageClass, ""), SizeGiB: valueOr(n.SizeGiB, 0)}
}

func fromAPINewVolumes(list *[]NewVolume) []volumes.New {
	var out []volumes.New
	for _, n := range valueOr(list, nil) {
		out = append(out, fromAPINewVolume(n))
	}
	return out
}

func toAPIVolumes(list []volumes.Volume) []Volume {
	out := make([]Volume, len(list))
	for i, v := range list {
		out[i] = toAPIVolume(v)
	}
	return out
}

func toAPIVolume(v volumes.Volume) Volume {
	return Volume{ID: v.ID, ProjectID: v.ProjectID, ClusterID: v.ClusterID, Name: v.Name, ServiceID: v.ServiceID,
		NodeID: v.NodeID, NodeName: omitEmpty(v.NodeName), StorageClass: omitEmpty(v.Class), SizeGiB: omitEmpty(v.SizeGiB), Made: v.Made,
		UsedBytes: v.Used, CapacityBytes: v.Capacity, ReadAt: v.ReadAt, CreatedAt: v.CreatedAt, CreatedBy: requestedBy(v.CreatedBy),
		Deleting: v.Deleting, Problem: omitEmpty(v.Problem)}
}

// toAPIMounts is nil without any, as the contract has it.
func toAPIMounts(list []volumes.Mount) *[]VolumeMount {
	if len(list) == 0 {
		return nil
	}
	out := make([]VolumeMount, len(list))
	for i, m := range list {
		out[i] = VolumeMount{VolumeID: m.Volume, Path: m.Path}
	}
	return &out
}
