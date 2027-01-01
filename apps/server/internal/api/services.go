package api

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/images"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// ServiceStore keeps projects' services, their variables and their releases, and queues their deploys.
type ServiceStore interface {
	Create(ctx context.Context, projectID uuid.UUID, n services.New) (services.Service, error)
	CreateFrom(ctx context.Context, projectID uuid.UUID, f services.FromTemplate) ([]services.Service, error)
	Connection(ctx context.Context, id uuid.UUID) (services.Connection, error)
	BucketConnection(ctx context.Context, id uuid.UUID) (services.BucketConnection, error)
	RotateKey(ctx context.Context, id uuid.UUID) (services.Service, error)
	List(ctx context.Context, projectID uuid.UUID) ([]services.Service, error)
	All(ctx context.Context) ([]services.Service, error)
	Get(ctx context.Context, id uuid.UUID) (services.Service, error)
	Update(ctx context.Context, id uuid.UUID, c services.Change) (services.Service, error)
	SetLayout(ctx context.Context, projectID uuid.UUID, placements []services.Placement) error
	Delete(ctx context.Context, id uuid.UUID, withVolumes bool) (services.Service, error)
	AddVolume(ctx context.Context, id uuid.UUID, n volumes.New) (services.Service, error)
	Mount(ctx context.Context, id, volume uuid.UUID, path string) (services.Service, error)
	Unmount(ctx context.Context, id, volume uuid.UUID) (services.Service, error)
	MoveVolumes(ctx context.Context, id, node uuid.UUID) (services.Service, error)
	Variables(ctx context.Context, id uuid.UUID) (map[string]string, error)
	SetVariables(ctx context.Context, id uuid.UUID, items []services.Variable) (map[string]string, error)
	AddVariables(ctx context.Context, id uuid.UUID, items []services.Variable) (map[string]string, error)
	SharedVariables(ctx context.Context, projectID uuid.UUID) (map[string]string, error)
	SetSharedVariables(ctx context.Context, projectID uuid.UUID, items []services.Variable) (map[string]string, error)
	LoginFor(ctx context.Context, id uuid.UUID, image string) (*images.Login, error)
	DeployProject(ctx context.Context, projectID uuid.UUID, only []uuid.UUID) ([]services.Release, error)
	Discard(ctx context.Context, projectID uuid.UUID, only []services.Discard) ([]services.Service, error)
	Deploy(ctx context.Context, ids []uuid.UUID) ([]services.Release, error)
	Redeploy(ctx context.Context, releaseID uuid.UUID) (services.Release, error)
	Releases(ctx context.Context, serviceID uuid.UUID, limit int) ([]services.Release, error)
	Release(ctx context.Context, id uuid.UUID) (services.Release, error)
	Logs(ctx context.Context, id uuid.UUID, after int64, limit int) ([]runlog.Line, error)
	Cancel(ctx context.Context, id uuid.UUID) (services.Release, error)
	DeleteRelease(ctx context.Context, id uuid.UUID) error
	Events(ctx context.Context, serviceID uuid.UUID, limit int) ([]services.Event, error)
	DeleteEvent(ctx context.Context, serviceID, id uuid.UUID) error
	ClearEvents(ctx context.Context, serviceID uuid.UUID) error
}

// ImageReader reads images from their registries.
type ImageReader interface {
	Read(ctx context.Context, ref string, login *images.Login, arch string) (images.Image, error)
}

// releasesShown is how many of a service's releases its list gives, newest first.
const releasesShown = 50

// ListServices returns the project's services, by name.
func (s *server) ListServices(ctx context.Context, req ListServicesRequestObject) (ListServicesResponseObject, error) {
	if _, err := s.Projects.Get(ctx, req.ProjectID); errors.Is(err, projects.ErrNotFound) {
		return ListServices404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	} else if err != nil {
		return nil, err
	}
	list, err := s.Services.List(ctx, req.ProjectID)
	if err != nil {
		return nil, err
	}
	return ListServices200JSONResponse{Items: toAPIServices(list)}, nil
}

// ListAllServices returns every project's services, by project and then by name.
func (s *server) ListAllServices(ctx context.Context, _ ListAllServicesRequestObject) (ListAllServicesResponseObject, error) {
	list, err := s.Services.All(ctx)
	if err != nil {
		return nil, err
	}
	return ListAllServices200JSONResponse{Items: toAPIServices(list)}, nil
}

// CreateService adds a service to the project, and deploys it unless asked not to.
func (s *server) CreateService(ctx context.Context, req CreateServiceRequestObject) (CreateServiceResponseObject, error) {
	b := req.Body
	svc, err := s.Services.Create(ctx, req.ProjectID, services.New{
		Name: b.Name, Settings: fromAPISettings(b.Settings), Login: fromAPILogin(b.Login),
		Variables: valueOr(b.Variables, nil), Volumes: fromAPINewVolumes(b.Volumes), Deploy: valueOr(b.Deploy, true),
	})
	if p, ok := invalidProblem("Invalid service", err); ok {
		return CreateService400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrProjectNotFound):
		return CreateService404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	case errors.Is(err, services.ErrNameTaken):
		return CreateService409ApplicationProblemPlusJSONResponse{serviceNameTaken()}, nil
	case errors.Is(err, services.ErrDeleting):
		return CreateService409ApplicationProblemPlusJSONResponse{projectDeleting()}, nil
	case err != nil:
		return nil, err
	}
	return CreateService201JSONResponse(toAPIService(svc)), nil
}

// DeployProject queues a release of each of the project's services with changes not deployed, or of those named.
func (s *server) DeployProject(ctx context.Context, req DeployProjectRequestObject) (DeployProjectResponseObject, error) {
	// Absent, it's every service with changes, and empty, none
	var only []uuid.UUID
	if ids := req.Body.ServiceIds; ids != nil {
		only = append([]uuid.UUID{}, *ids...)
	}
	list, err := s.Services.DeployProject(ctx, req.ProjectID, only)
	switch {
	case errors.Is(err, services.ErrProjectNotFound):
		return DeployProject404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	case errors.Is(err, services.ErrNotFound):
		return DeployProject404ApplicationProblemPlusJSONResponse{notTheProjects()}, nil
	case errors.Is(err, services.ErrDeleting):
		return DeployProject409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case errors.Is(err, services.ErrNoImage):
		return DeployProject409ApplicationProblemPlusJSONResponse{serviceWithoutImage()}, nil
	case err != nil:
		return nil, err
	}
	return DeployProject202JSONResponse{Items: toAPIReleases(list)}, nil
}

// DiscardChanges puts the drafts of the project's services back as they're deployed, in the changes named or in all.
func (s *server) DiscardChanges(ctx context.Context, req DiscardChangesRequestObject) (DiscardChangesResponseObject, error) {
	// Absent, it's every service with changes, and empty, none
	var only []services.Discard
	if list := req.Body.Services; list != nil {
		only = make([]services.Discard, len(*list))
		for i, d := range *list {
			only[i] = services.Discard{Service: d.ServiceID}
			if d.Changes != nil {
				only[i].Changes = append([]string{}, *d.Changes...)
			}
		}
	}
	list, err := s.Services.Discard(ctx, req.ProjectID, only)
	if tied, ok := errors.AsType[*services.TiedError](err); ok {
		return DiscardChanges409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "Can't go alone", tied.Error()))}, nil
	}
	switch {
	case errors.Is(err, services.ErrProjectNotFound):
		return DiscardChanges404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	case errors.Is(err, services.ErrNotFound):
		return DiscardChanges404ApplicationProblemPlusJSONResponse{notTheProjects()}, nil
	case errors.Is(err, services.ErrDeleting):
		return DiscardChanges409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case err != nil:
		return nil, err
	}
	return DiscardChanges200JSONResponse{Items: toAPIServices(list)}, nil
}

// UpdateProjectLayout saves where the named services of the project sit on its canvas.
func (s *server) UpdateProjectLayout(ctx context.Context, req UpdateProjectLayoutRequestObject) (UpdateProjectLayoutResponseObject, error) {
	items := req.Body.Items
	placements := make([]services.Placement, len(items))
	for i, item := range items {
		placements[i] = services.Placement{
			ServiceID: item.ServiceID,
			Position:  services.Position{X: item.Position.X, Y: item.Position.Y},
		}
	}
	err := s.Services.SetLayout(ctx, req.ProjectID, placements)
	if p, ok := invalidProblem("Invalid layout", err); ok {
		return UpdateProjectLayout400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrProjectNotFound):
		return UpdateProjectLayout404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	case err != nil:
		return nil, err
	}
	return UpdateProjectLayout204Response{}, nil
}

// GetService returns one service.
func (s *server) GetService(ctx context.Context, req GetServiceRequestObject) (GetServiceResponseObject, error) {
	svc, err := s.Services.Get(ctx, req.ServiceID)
	if errors.Is(err, services.ErrNotFound) {
		return GetService404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetService200JSONResponse(toAPIService(svc)), nil
}

// UpdateService changes the service's draft; its replicas change once it's deployed.
func (s *server) UpdateService(ctx context.Context, req UpdateServiceRequestObject) (UpdateServiceResponseObject, error) {
	b := req.Body
	c := services.Change{Name: b.Name, Login: fromAPILogin(b.Login), RemoveLogin: valueOr(b.RemoveLogin, false)}
	if b.Settings != nil {
		settings := fromAPISettings(*b.Settings)
		c.Settings = &settings
	}
	svc, err := s.Services.Update(ctx, req.ServiceID, c)
	if p, ok := invalidProblem("Invalid service", err); ok {
		return UpdateService400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrNotFound):
		return UpdateService404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrNameTaken):
		return UpdateService409ApplicationProblemPlusJSONResponse{serviceNameTaken()}, nil
	case errors.Is(err, services.ErrDeleting):
		return UpdateService409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case err != nil:
		return nil, err
	}
	return UpdateService200JSONResponse(toAPIService(svc)), nil
}

// DeleteService queues the deletion of the service's objects, after which it goes, and its volumes after it when asked to.
func (s *server) DeleteService(ctx context.Context, req DeleteServiceRequestObject) (DeleteServiceResponseObject, error) {
	svc, err := s.Services.Delete(ctx, req.ServiceID, valueOr(req.Params.Volumes, KeepVolumes) == DeleteVolumes)
	if errors.Is(err, services.ErrNotFound) {
		return DeleteService404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return DeleteService202JSONResponse(toAPIService(svc)), nil
}

// ListReleases returns the service's latest releases, newest first.
func (s *server) ListReleases(ctx context.Context, req ListReleasesRequestObject) (ListReleasesResponseObject, error) {
	list, err := s.Services.Releases(ctx, req.ServiceID, releasesShown)
	if errors.Is(err, services.ErrNotFound) {
		return ListReleases404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return ListReleases200JSONResponse{Items: toAPIReleases(list)}, nil
}

// CreateRelease queues a release of the service, of its draft or of an earlier release.
func (s *server) CreateRelease(ctx context.Context, req CreateReleaseRequestObject) (CreateReleaseResponseObject, error) {
	var r services.Release
	var err error
	if id := req.Body.RedeployOf; id != nil {
		if r, err = s.Services.Release(ctx, *id); err == nil && r.ServiceID != req.ServiceID {
			err = services.ErrReleaseNotFound
		}
		if err == nil {
			r, err = s.Services.Redeploy(ctx, *id)
		}
	} else {
		var list []services.Release
		if list, err = s.Services.Deploy(ctx, []uuid.UUID{req.ServiceID}); err == nil {
			r = list[0]
		}
	}
	switch {
	case errors.Is(err, services.ErrReleaseNotFound):
		p := problem(http.StatusBadRequest, "Invalid release", "The release to deploy again isn't one of the service's.")
		p.Errors = &[]FieldError{{Field: "redeployOf", Message: "doesn't match any of the service's releases"}}
		return CreateRelease400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	case errors.Is(err, services.ErrNotFound):
		return CreateRelease404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrVolumeGone):
		return CreateRelease409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, "Its volume is gone",
			"The release mounts a volume that was deleted since, so it can't run as it did."))}, nil
	case errors.Is(err, services.ErrDeleting):
		return CreateRelease409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case errors.Is(err, services.ErrNoImage):
		return CreateRelease409ApplicationProblemPlusJSONResponse{serviceWithoutImage()}, nil
	case err != nil:
		return nil, err
	}
	return CreateRelease202JSONResponse(toAPIRelease(r)), nil
}

// GetRelease returns one release.
func (s *server) GetRelease(ctx context.Context, req GetReleaseRequestObject) (GetReleaseResponseObject, error) {
	r, err := s.Services.Release(ctx, req.ReleaseID)
	if errors.Is(err, services.ErrReleaseNotFound) {
		return GetRelease404ApplicationProblemPlusJSONResponse{releaseNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetRelease200JSONResponse(toAPIRelease(r)), nil
}

// StreamReleaseLogs streams the release's deploy log as it's written, ending once it's done.
func (s *server) StreamReleaseLogs(ctx context.Context, req StreamReleaseLogsRequestObject) (StreamReleaseLogsResponseObject, error) {
	if _, err := s.Services.Release(ctx, req.ReleaseID); errors.Is(err, services.ErrReleaseNotFound) {
		return StreamReleaseLogs404ApplicationProblemPlusJSONResponse{releaseNotFound()}, nil
	} else if err != nil {
		return nil, err
	}
	status := func(ctx context.Context) (string, error) {
		r, err := s.Services.Release(ctx, req.ReleaseID)
		// A release goes only with its service, whose deploys are over then
		if errors.Is(err, services.ErrReleaseNotFound) {
			return string(services.ReleaseFailed), nil
		}
		return string(r.Status), err
	}
	logs := func(ctx context.Context, after int64, limit int) ([]runlog.Line, error) {
		return s.Services.Logs(ctx, req.ReleaseID, after, limit)
	}
	over := func(status string) bool { return services.ReleaseStatus(status).Done() }
	return newLogStream(ctx, req.ReleaseID, req.Params.LastEventID, status, logs, over), nil
}

// InspectImage reads an image from its registry, for its build for the cluster's nodes when the cluster is given, with
// the login given or the one the service it's for has saved.
func (s *server) InspectImage(ctx context.Context, req InspectImageRequestObject) (InspectImageResponseObject, error) {
	b := req.Body
	arch := ""
	if b.ClusterID != nil {
		if _, err := s.Clusters.Get(ctx, *b.ClusterID); errors.Is(err, clusters.ErrNotFound) {
			p := problem(http.StatusBadRequest, "Invalid image", "The cluster doesn't exist.")
			p.Errors = &[]FieldError{{Field: "clusterId", Message: "doesn't match any cluster"}}
			return InspectImage400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
		} else if err != nil {
			return nil, err
		}
		var err error
		if arch, err = s.clusterArch(ctx, *b.ClusterID); err != nil {
			return nil, err
		}
	}
	login := fromAPILogin(b.Login)
	if login == nil && b.ServiceID != nil {
		var err error
		if login, err = s.Services.LoginFor(ctx, *b.ServiceID, b.Image); errors.Is(err, services.ErrNotFound) {
			p := problem(http.StatusBadRequest, "Invalid image", "The service doesn't exist.")
			p.Errors = &[]FieldError{{Field: "serviceId", Message: "doesn't match any service"}}
			return InspectImage400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
		} else if err != nil {
			return nil, err
		}
	}
	img, err := s.Images.Read(ctx, b.Image, login, arch)
	if imgErr, ok := errors.AsType[*images.Error](err); ok {
		return InspectImage422ApplicationProblemPlusJSONResponse{
			Status: http.StatusUnprocessableEntity, Title: "Couldn't read the image", Detail: imgErr.Reason, Kind: ImageProblemKind(imgErr.Kind),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return InspectImage200JSONResponse(toAPIImage(img)), nil
}

// clusterArch is the architecture most of the cluster's nodes have, as Velrod last read them; empty until it has.
func (s *server) clusterArch(ctx context.Context, clusterID uuid.UUID) (string, error) {
	health, err := s.Metrics.NodesHealth(ctx, []uuid.UUID{clusterID})
	if err != nil {
		return "", err
	}
	count := map[string]int{}
	for _, h := range health {
		if h.Kubernetes != nil && h.Kubernetes.Architecture != "" {
			count[h.Kubernetes.Architecture]++
		}
	}
	archs := slices.Sorted(maps.Keys(count))
	if len(archs) == 0 {
		return "", nil
	}
	return slices.MaxFunc(archs, func(a, b string) int { return cmp.Or(cmp.Compare(count[a], count[b]), cmp.Compare(b, a)) }), nil
}

func serviceNotFound() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Service not found", "No service has this ID."))
}

func notTheProjects() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Service not found", "One of the services isn't the project's."))
}

func releaseNotFound() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Release not found", "No release has this ID."))
}

func serviceNameTaken() ConflictApplicationProblemPlusJSONResponse {
	p := problem(http.StatusConflict, "Service clashes with another", services.ErrNameTaken.Error())
	p.Errors = &[]FieldError{{Field: "name", Message: "is already used by another service of the project, or makes the same hostname"}}
	return ConflictApplicationProblemPlusJSONResponse(p)
}

func projectDeleting() ConflictApplicationProblemPlusJSONResponse {
	return ConflictApplicationProblemPlusJSONResponse(
		problem(http.StatusConflict, "Being deleted", "The project is being deleted, so it can't take services."))
}

func serviceDeleting() ConflictApplicationProblemPlusJSONResponse {
	return ConflictApplicationProblemPlusJSONResponse(
		problem(http.StatusConflict, "Being deleted", "The service or its project is being deleted, so it can't change."))
}

func serviceWithoutImage() ConflictApplicationProblemPlusJSONResponse {
	return ConflictApplicationProblemPlusJSONResponse(
		problem(http.StatusConflict, "Nothing to deploy", "The service has no image yet. Give it one in its settings first."))
}

// fromAPISettings leaves mounts out, which change on their own.
func fromAPISettings(s ServiceSettings) services.Settings {
	ports := make([]services.Port, len(s.Ports))
	for i, p := range s.Ports {
		ports[i] = services.Port{Number: p.Number, OnNodes: p.OnNodes}
	}
	return services.Settings{Image: s.Image, Ports: ports, Health: s.Health, CPU: s.CPU, Memory: s.Memory, Replicas: s.Replicas,
		PreDeploy: valueOr(s.PreDeploy, ""), Start: valueOr(s.Start, "")}
}

func toAPISettings(s services.Settings) ServiceSettings {
	ports := make([]ServicePort, len(s.Ports))
	for i, p := range s.Ports {
		ports[i] = ServicePort{Number: p.Number, OnNodes: p.OnNodes}
	}
	return ServiceSettings{Image: s.Image, Ports: ports, Health: s.Health, CPU: s.CPU, Memory: s.Memory, Replicas: s.Replicas,
		PreDeploy: omitEmpty(s.PreDeploy), Start: omitEmpty(s.Start), Mounts: toAPIMounts(s.Mounts)}
}

func fromAPILogin(l *RegistryLogin) *images.Login {
	if l == nil {
		return nil
	}
	return &images.Login{Username: l.Username, Password: l.Password}
}

func toAPIServices(list []services.Service) []Service {
	out := make([]Service, len(list))
	for i, svc := range list {
		out[i] = toAPIService(svc)
	}
	return out
}

func toAPIService(svc services.Service) Service {
	out := Service{
		ID: svc.ID, ProjectID: svc.ProjectID, Name: svc.Name, Hostname: svc.Hostname,
		Position:  ServicePosition{X: svc.Position.X, Y: svc.Position.Y},
		CreatedAt: svc.CreatedAt, CreatedBy: requestedBy(svc.CreatedBy), Deleting: svc.Deleting, Problem: omitEmpty(svc.Problem),
		Settings: toAPISettings(svc.Settings), Login: svc.Login, Staged: svc.Staged, Changes: toAPIChanges(svc.Changes), StagedReason: omitEmpty(svc.StagedReason),
		Uses: orEmpty(svc.Uses), VariablesProblem: omitEmpty(svc.VariablesProblem), Stopped: svc.Stopped, Domains: toAPIDomains(svc.Domains),
		Volumes: toAPIVolumes(svc.Volumes), MoveTo: nameOf(svc.MoveTo), Database: toAPIDatabase(svc.Settings), Bucket: toAPIBucket(svc),
	}
	if svc.Live != nil {
		live := toAPIRelease(*svc.Live)
		out.Live = &live
	}
	if svc.Latest != nil {
		latest := toAPIRelease(*svc.Latest)
		out.Latest = &latest
	}
	if st := svc.Status; st != nil {
		replicas := make([]Replica, len(st.Replicas))
		for i, r := range st.Replicas {
			replicas[i] = Replica{Name: r.Name, Node: omitEmpty(r.Node), Ready: r.Ready, Restarts: int(r.Restarts),
				Reason: omitEmpty(r.Reason), Release: r.Release, StartedAt: r.StartedAt}
			if stop := r.LastStop; stop != nil {
				replicas[i].LastStop = &ReplicaStop{Reason: omitEmpty(stop.Reason), ExitCode: int(stop.ExitCode), At: stop.At}
			}
		}
		out.Status = &ServiceStatus{Desired: st.Desired, Ready: st.Ready, Updated: st.Updated, Available: st.Available,
			Replicas: replicas, ReadAt: st.ReadAt}
	}
	return out
}

func toAPIChanges(list []services.StagedChange) []StagedChange {
	out := make([]StagedChange, len(list))
	for i, c := range list {
		out[i] = StagedChange{ID: c.ID(), What: StagedChangeWhat(c.What), Kind: StagedChangeKind(c.Kind), Name: omitEmpty(c.Name), VolumeID: omitEmpty(c.Volume)}
	}
	return out
}

func toAPIReleases(list []services.Release) []Release {
	out := make([]Release, len(list))
	for i, r := range list {
		out[i] = toAPIRelease(r)
	}
	return out
}

func toAPIRelease(r services.Release) Release {
	out := Release{
		ID: r.ID, ServiceID: r.ServiceID, Number: r.Number, Status: ReleaseStatus(r.Status), Settings: toAPISettings(r.Settings),
		Image: omitEmpty(r.Image), Platforms: orEmpty(r.Platforms), User: omitEmpty(r.User), Reason: omitEmpty(r.Reason),
		RequestedBy: requestedBy(r.RequestedBy), CancelledBy: requestedBy(r.CancelledBy), CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt, MoveTo: nameOf(r.MoveTo),
	}
	if r.RedeployOfNumber > 0 {
		out.RedeployOf = &r.RedeployOfNumber
	}
	if len(r.NodePorts) > 0 {
		ports := make([]NodePort, 0, len(r.NodePorts))
		for _, port := range slices.Sorted(maps.Keys(r.NodePorts)) {
			ports = append(ports, NodePort{Port: port, NodePort: r.NodePorts[port]})
		}
		out.NodePorts = &ports
	}
	return out
}

// nameOf is the name of the node volumes move to, nil when they stay.
func nameOf(to *services.Destination) *string {
	if to == nil {
		return nil
	}
	return &to.Name
}

func toAPIImage(img images.Image) ImageDetails {
	return ImageDetails{
		Repository: img.Repository, Tag: omitEmpty(img.Tag), Digest: img.Digest, Platforms: orEmpty(img.Platforms),
		Ports: orEmpty(img.Ports), User: img.User, Root: img.Root(), Volumes: orEmpty(img.Volumes), Size: img.Size,
		Title: omitEmpty(img.Title), Source: omitEmpty(img.Source),
	}
}

// orEmpty gives a list the contract requires as itself, or empty where it's nil, so it's never null.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
