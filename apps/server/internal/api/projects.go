package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/projects"
)

// ProjectStore keeps projects, with their namespaces on their clusters.
type ProjectStore interface {
	Create(ctx context.Context, n projects.New) (projects.Project, error)
	List(ctx context.Context) ([]projects.Project, error)
	Get(ctx context.Context, id uuid.UUID) (projects.Project, error)
	Update(ctx context.Context, id uuid.UUID, c projects.Change) (projects.Project, error)
	Visit(ctx context.Context, id uuid.UUID) error
	Delete(ctx context.Context, id uuid.UUID) (projects.Project, error)
}

// ListProjects returns every project, by name.
func (s *server) ListProjects(ctx context.Context, _ ListProjectsRequestObject) (ListProjectsResponseObject, error) {
	list, err := s.Projects.List(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]Project, len(list))
	for i, p := range list {
		items[i] = toAPIProject(p)
	}
	return ListProjects200JSONResponse{Items: items}, nil
}

// CreateProject makes a project with its production environment, a namespace ready for services on its cluster.
func (s *server) CreateProject(ctx context.Context, req CreateProjectRequestObject) (CreateProjectResponseObject, error) {
	b := req.Body
	p, err := s.Projects.Create(ctx, projects.New{Name: b.Name, Description: valueOr(b.Description, ""), ClusterID: b.ClusterID,
		Namespace: valueOr(b.Namespace, "")})
	if p, ok := invalidProblem("Invalid project", err); ok {
		return CreateProject400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if conflict, ok := projectConflict(err); ok {
		p := problem(http.StatusConflict, "Project clashes with another", err.Error())
		p.Errors = &[]FieldError{conflict}
		return CreateProject409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	unchanged := func(title, detail string, fields ...FieldError) CreateProjectResponseObject {
		p := problem(http.StatusUnprocessableEntity, title, detail)
		if len(fields) > 0 {
			p.Errors = &fields
		}
		return CreateProject422ApplicationProblemPlusJSONResponse{ClusterUnchangedApplicationProblemPlusJSONResponse(p)}
	}
	switch clusterErr, isClusterErr := errors.AsType[*projects.ClusterError](err); {
	case errors.Is(err, projects.ErrClusterNotFound):
		p := problem(http.StatusBadRequest, "Invalid project", "The cluster doesn't exist.")
		p.Errors = &[]FieldError{{Field: "clusterId", Message: "doesn't match any cluster"}}
		return CreateProject400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	case errors.Is(err, projects.ErrClusterNotReady):
		return unchanged("Cluster not ready", "The cluster isn't set up, or it's being deleted, so it can't take projects.",
			FieldError{Field: "clusterId", Message: "isn't set up, or is being deleted"}), nil
	case isClusterErr:
		return unchanged("Couldn't make the namespace", clusterErr.Reason), nil
	case err != nil:
		return nil, err
	}
	return CreateProject201JSONResponse(toAPIProject(p)), nil
}

// projectConflict names the field that clashes with another project, or with a namespace on the cluster.
func projectConflict(err error) (FieldError, bool) {
	switch {
	case errors.Is(err, projects.ErrNameTaken):
		return FieldError{Field: "name", Message: "is already used by another project"}, true
	case errors.Is(err, projects.ErrNamespaceTaken):
		return FieldError{Field: "namespace", Message: "is already used by another project on this cluster"}, true
	case errors.Is(err, projects.ErrNamespaceExists):
		return FieldError{Field: "namespace", Message: "already exists on the cluster, and isn't one Velrod made for a project"}, true
	}
	return FieldError{}, false
}

// GetProject returns one project.
func (s *server) GetProject(ctx context.Context, req GetProjectRequestObject) (GetProjectResponseObject, error) {
	p, err := s.Projects.Get(ctx, req.ProjectID)
	if errors.Is(err, projects.ErrNotFound) {
		return GetProject404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetProject200JSONResponse(toAPIProject(p)), nil
}

// UpdateProject renames the project, or changes its description.
func (s *server) UpdateProject(ctx context.Context, req UpdateProjectRequestObject) (UpdateProjectResponseObject, error) {
	p, err := s.Projects.Update(ctx, req.ProjectID, projects.Change{Name: req.Body.Name, Description: req.Body.Description})
	if p, ok := invalidProblem("Invalid project", err); ok {
		return UpdateProject400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if conflict, ok := projectConflict(err); ok {
		p := problem(http.StatusConflict, "Project clashes with another", err.Error())
		p.Errors = &[]FieldError{conflict}
		return UpdateProject409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, projects.ErrNotFound):
		return UpdateProject404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	case errors.Is(err, projects.ErrDeleting):
		return UpdateProject409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "Being deleted", "The project is being deleted, so it can't change."))}, nil
	case err != nil:
		return nil, err
	}
	return UpdateProject200JSONResponse(toAPIProject(p)), nil
}

// DeleteProject queues the deletion of the project's namespace, after which the project goes.
func (s *server) DeleteProject(ctx context.Context, req DeleteProjectRequestObject) (DeleteProjectResponseObject, error) {
	p, err := s.Projects.Delete(ctx, req.ProjectID)
	if errors.Is(err, projects.ErrNotFound) {
		return DeleteProject404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return DeleteProject202JSONResponse(toAPIProject(p)), nil
}

// VisitProject records that the person signed in opened the project now.
func (s *server) VisitProject(ctx context.Context, req VisitProjectRequestObject) (VisitProjectResponseObject, error) {
	err := s.Projects.Visit(ctx, req.ProjectID)
	if errors.Is(err, projects.ErrNotFound) {
		return VisitProject404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return VisitProject204Response{}, nil
}

func projectNotFound() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Project not found", "No project has this ID."))
}

func toAPIProject(p projects.Project) Project {
	e := p.Environment
	return Project{
		ID: p.ID, Name: p.Name, Description: p.Description, CreatedAt: p.CreatedAt, CreatedBy: requestedBy(p.CreatedBy),
		Deleting: p.Deleting, Problem: omitEmpty(p.Problem), VisitedAt: p.VisitedAt,
		Environment: Environment{ID: e.ID, Name: e.Name, ClusterID: e.ClusterID, ClusterName: e.ClusterName, Namespace: e.Namespace},
	}
}
