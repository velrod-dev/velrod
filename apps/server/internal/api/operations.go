package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/services"
)

// ServiceOperator acts on services' live releases in their clusters, as *services.Deployer does.
type ServiceOperator interface {
	Restart(ctx context.Context, id uuid.UUID) (services.Service, error)
	Stop(ctx context.Context, id uuid.UUID) (services.Service, error)
	Start(ctx context.Context, id uuid.UUID) (services.Service, error)
}

// eventsShown is how many of a service's events its list gives, newest first.
const eventsShown = 50

// RestartService replaces the service's replicas with new ones, one rollout at a time.
func (s *server) RestartService(ctx context.Context, req RestartServiceRequestObject) (RestartServiceResponseObject, error) {
	svc, err := s.Operator.Restart(ctx, req.ServiceID)
	if out, ok := operationProblem(err); ok {
		switch out.Status {
		case http.StatusNotFound:
			return RestartService404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(out)}, nil
		case http.StatusConflict:
			return RestartService409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(out)}, nil
		default:
			return RestartService422ApplicationProblemPlusJSONResponse{ClusterUnchangedApplicationProblemPlusJSONResponse(out)}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return RestartService202JSONResponse(toAPIService(svc)), nil
}

// StopService stops every replica of the service.
func (s *server) StopService(ctx context.Context, req StopServiceRequestObject) (StopServiceResponseObject, error) {
	svc, err := s.Operator.Stop(ctx, req.ServiceID)
	if out, ok := operationProblem(err); ok {
		switch out.Status {
		case http.StatusNotFound:
			return StopService404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(out)}, nil
		case http.StatusConflict:
			return StopService409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(out)}, nil
		default:
			return StopService422ApplicationProblemPlusJSONResponse{ClusterUnchangedApplicationProblemPlusJSONResponse(out)}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return StopService200JSONResponse(toAPIService(svc)), nil
}

// StartService runs the service's live release again.
func (s *server) StartService(ctx context.Context, req StartServiceRequestObject) (StartServiceResponseObject, error) {
	svc, err := s.Operator.Start(ctx, req.ServiceID)
	if out, ok := operationProblem(err); ok {
		switch out.Status {
		case http.StatusNotFound:
			return StartService404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(out)}, nil
		case http.StatusConflict:
			return StartService409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(out)}, nil
		default:
			return StartService422ApplicationProblemPlusJSONResponse{ClusterUnchangedApplicationProblemPlusJSONResponse(out)}, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return StartService200JSONResponse(toAPIService(svc)), nil
}

// operationProblem is the problem an action on a service answers with, when it's one the caller can act on.
func operationProblem(err error) (Problem, bool) {
	conflict := func(title, detail string) (Problem, bool) { return problem(http.StatusConflict, title, detail), true }
	switch clusterErr, isClusterErr := errors.AsType[*services.ClusterError](err); {
	case errors.Is(err, services.ErrNotFound):
		return Problem(serviceNotFound()), true
	case errors.Is(err, services.ErrDeleting):
		return Problem(serviceDeleting()), true
	case errors.Is(err, services.ErrDeploying):
		return conflict("Deploy on its way", "A release of the service is on its way. Wait for it to finish, or cancel it, and try again.")
	case errors.Is(err, services.ErrNotDeployed):
		return conflict("Not deployed", "The service has no live release yet. Deploy it first.")
	case errors.Is(err, services.ErrStopped):
		return conflict("Stopped", "The service is stopped, so it has no replicas to restart. Start it instead.")
	case isClusterErr:
		return problem(http.StatusUnprocessableEntity, "Couldn't change the cluster", clusterErr.Reason), true
	}
	return Problem{}, false
}

// CancelRelease cancels a queued or deploying release.
func (s *server) CancelRelease(ctx context.Context, req CancelReleaseRequestObject) (CancelReleaseResponseObject, error) {
	r, err := s.Services.Cancel(ctx, req.ReleaseID)
	switch {
	case errors.Is(err, services.ErrReleaseNotFound):
		return CancelRelease404ApplicationProblemPlusJSONResponse{releaseNotFound()}, nil
	case errors.Is(err, services.ErrReleaseDone):
		return CancelRelease409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "Already over", "The release is over, so there's nothing to cancel."))}, nil
	case err != nil:
		return nil, err
	}
	return CancelRelease202JSONResponse(toAPIRelease(r)), nil
}

// ListServiceEvents returns what happened to the service, newest first.
func (s *server) ListServiceEvents(ctx context.Context, req ListServiceEventsRequestObject) (ListServiceEventsResponseObject, error) {
	list, err := s.Services.Events(ctx, req.ServiceID, eventsShown)
	if errors.Is(err, services.ErrNotFound) {
		return ListServiceEvents404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	items := make([]ServiceEvent, len(list))
	for i, e := range list {
		items[i] = ServiceEvent{ID: e.ID, At: e.At, Kind: ServiceEventKind(e.Kind), Message: e.Message, Actor: requestedBy(e.Actor)}
		if e.Release > 0 {
			items[i].Release = &e.Release
		}
	}
	return ListServiceEvents200JSONResponse{Items: items}, nil
}
