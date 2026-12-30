package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/velrod-dev/velrod/apps/server/internal/services"
)

// ListVariables returns the names of the service's variables, without their values.
func (s *server) ListVariables(ctx context.Context, req ListVariablesRequestObject) (ListVariablesResponseObject, error) {
	vars, err := s.Services.Variables(ctx, req.ServiceID)
	if errors.Is(err, services.ErrNotFound) {
		return ListVariables404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return ListVariables200JSONResponse{Items: toAPIVariables(vars, false)}, nil
}

// SetVariables makes the service's variables, in its draft, the ones given.
func (s *server) SetVariables(ctx context.Context, req SetVariablesRequestObject) (SetVariablesResponseObject, error) {
	vars, err := s.Services.SetVariables(ctx, req.ServiceID, fromAPIVariables(*req.Body))
	if p, ok := invalidProblem("Invalid variables", err); ok {
		return SetVariables400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrNotFound):
		return SetVariables404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrDeleting):
		return SetVariables409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case err != nil:
		return nil, err
	}
	return SetVariables200JSONResponse{Items: toAPIVariables(vars, false)}, nil
}

// SetVariable gives the service's draft one variable, and leaves the rest.
func (s *server) SetVariable(ctx context.Context, req SetVariableRequestObject) (SetVariableResponseObject, error) {
	err := s.Services.SetVariable(ctx, req.ServiceID, req.Key, req.Body.Value)
	if p, ok := invalidProblem("Invalid variable", err); ok {
		return SetVariable400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrNotFound):
		return SetVariable404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrDeleting):
		return SetVariable409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case err != nil:
		return nil, err
	}
	return SetVariable204Response{}, nil
}

// RevealVariables returns the service's variables with their values, for those who may deploy it.
func (s *server) RevealVariables(ctx context.Context, req RevealVariablesRequestObject) (RevealVariablesResponseObject, error) {
	vars, err := s.Services.Variables(ctx, req.ServiceID)
	if errors.Is(err, services.ErrNotFound) {
		return RevealVariables404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return RevealVariables200JSONResponse{Items: toAPIVariables(vars, true)}, nil
}

// ListSharedVariables returns the names of the project's own variables, without their values.
func (s *server) ListSharedVariables(ctx context.Context, req ListSharedVariablesRequestObject) (ListSharedVariablesResponseObject, error) {
	vars, err := s.Services.SharedVariables(ctx, req.ProjectID)
	if errors.Is(err, services.ErrProjectNotFound) {
		return ListSharedVariables404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return ListSharedVariables200JSONResponse{Items: toAPIVariables(vars, false)}, nil
}

// SetSharedVariables makes the project's own variables the ones given.
func (s *server) SetSharedVariables(ctx context.Context, req SetSharedVariablesRequestObject) (SetSharedVariablesResponseObject, error) {
	vars, err := s.Services.SetSharedVariables(ctx, req.ProjectID, fromAPIVariables(*req.Body))
	if p, ok := invalidProblem("Invalid variables", err); ok {
		return SetSharedVariables400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrProjectNotFound):
		return SetSharedVariables404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	case errors.Is(err, services.ErrDeleting):
		return SetSharedVariables409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "Being deleted", "The project is being deleted, so its variables can't change."))}, nil
	case err != nil:
		return nil, err
	}
	return SetSharedVariables200JSONResponse{Items: toAPIVariables(vars, false)}, nil
}

// RevealSharedVariables returns the project's own variables with their values, for those who may deploy its services.
func (s *server) RevealSharedVariables(ctx context.Context, req RevealSharedVariablesRequestObject) (RevealSharedVariablesResponseObject, error) {
	vars, err := s.Services.SharedVariables(ctx, req.ProjectID)
	if errors.Is(err, services.ErrProjectNotFound) {
		return RevealSharedVariables404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return RevealSharedVariables200JSONResponse{Items: toAPIVariables(vars, true)}, nil
}

func fromAPIVariables(list VariableList) []services.Variable {
	items := make([]services.Variable, len(list.Items))
	for i, v := range list.Items {
		items[i] = services.Variable{Key: v.Key, Value: v.Value}
	}
	return items
}

func toAPIVariables(vars map[string]string, reveal bool) []Variable {
	out := make([]Variable, 0, len(vars))
	for _, key := range slices.Sorted(maps.Keys(vars)) {
		v := Variable{Key: key}
		if refs := services.References(vars[key]); len(refs) > 0 {
			v.References = &refs
		}
		if reveal {
			value := vars[key]
			v.Value = &value
		}
		out = append(out, v)
	}
	return out
}
