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
	RevokeOldKeys(ctx context.Context, id uuid.UUID) (services.Service, error)
}

// eventsShown is how many of a service's events its list gives, newest first.
const eventsShown = 50

// RestartService replaces the service's replicas with new ones, as a deploy rolls them out.
func (s *server) RestartService(ctx context.Context, req RestartServiceRequestObject) (RestartServiceResponseObject, error) {
	svc, err := s.Operator.Restart(ctx, req.ServiceID)
	if p, ok := operationProblem(err); ok {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	return RestartService202JSONResponse(toAPIService(svc)), nil
}

// StopService stops every replica of the service.
func (s *server) StopService(ctx context.Context, req StopServiceRequestObject) (StopServiceResponseObject, error) {
	svc, err := s.Operator.Stop(ctx, req.ServiceID)
	if p, ok := operationProblem(err); ok {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	return StopService200JSONResponse(toAPIService(svc)), nil
}

// StartService runs the service's live release again.
func (s *server) StartService(ctx context.Context, req StartServiceRequestObject) (StartServiceResponseObject, error) {
	svc, err := s.Operator.Start(ctx, req.ServiceID)
	if p, ok := operationProblem(err); ok {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	return StartService200JSONResponse(toAPIService(svc)), nil
}

// operationRefused answers any action on a service with why it wasn't taken: every one refuses in the same ways.
type operationRefused Problem

func (p operationRefused) VisitRestartServiceResponse(w http.ResponseWriter) error { return p.write(w) }

func (p operationRefused) VisitStopServiceResponse(w http.ResponseWriter) error { return p.write(w) }

func (p operationRefused) VisitStartServiceResponse(w http.ResponseWriter) error { return p.write(w) }

func (p operationRefused) write(w http.ResponseWriter) error {
	writeProblem(w, Problem(p))
	return nil
}

// operationProblem is what an action on a service answers with, when it's something the caller can act on.
func operationProblem(err error) (operationRefused, bool) {
	refuse := func(status int, title, detail string) (operationRefused, bool) {
		return operationRefused(problem(status, title, detail)), true
	}
	switch clusterErr, isClusterErr := errors.AsType[*services.ClusterError](err); {
	case errors.Is(err, services.ErrNotFound):
		return operationRefused(serviceNotFound()), true
	case errors.Is(err, services.ErrDeleting):
		return operationRefused(serviceDeleting()), true
	case errors.Is(err, services.ErrDeploying):
		return refuse(http.StatusConflict, "Deploy on its way", "A release of the service is on its way. Wait for it to finish, or cancel it, and try again.")
	case errors.Is(err, services.ErrNotDeployed):
		return refuse(http.StatusConflict, "Not deployed", "The service has no live release yet. Deploy it first.")
	case errors.Is(err, services.ErrStopped):
		return refuse(http.StatusConflict, "Stopped", "The service is stopped, so none of its replicas run. Start it first.")
	case isClusterErr:
		return refuse(http.StatusUnprocessableEntity, "Couldn't change the cluster", clusterErr.Reason)
	}
	return operationRefused{}, false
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

// DeleteServiceEvent deletes one thing that happened to the service.
func (s *server) DeleteServiceEvent(ctx context.Context, req DeleteServiceEventRequestObject) (DeleteServiceEventResponseObject, error) {
	err := s.Services.DeleteEvent(ctx, req.ServiceID, req.EventID)
	if errors.Is(err, services.ErrEventNotFound) {
		return DeleteServiceEvent404ApplicationProblemPlusJSONResponse{NotFoundApplicationProblemPlusJSONResponse(
			problem(http.StatusNotFound, "Event not found", "The service has no event with this ID."))}, nil
	}
	if err != nil {
		return nil, err
	}
	return DeleteServiceEvent204Response{}, nil
}

// ClearServiceEvents deletes everything that happened to the service.
func (s *server) ClearServiceEvents(ctx context.Context, req ClearServiceEventsRequestObject) (ClearServiceEventsResponseObject, error) {
	err := s.Services.ClearEvents(ctx, req.ServiceID)
	if errors.Is(err, services.ErrNotFound) {
		return ClearServiceEvents404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return ClearServiceEvents204Response{}, nil
}

// DeleteRelease deletes one of a service's earlier releases.
func (s *server) DeleteRelease(ctx context.Context, req DeleteReleaseRequestObject) (DeleteReleaseResponseObject, error) {
	err := s.Services.DeleteRelease(ctx, req.ReleaseID)
	if kept, ok := errors.AsType[*services.KeptError](err); ok {
		return DeleteRelease409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "The release stays", kept.Reason))}, nil
	}
	if errors.Is(err, services.ErrReleaseNotFound) {
		return DeleteRelease404ApplicationProblemPlusJSONResponse{releaseNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return DeleteRelease204Response{}, nil
}
