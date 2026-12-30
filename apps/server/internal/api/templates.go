package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/services"
	"github.com/velrod-dev/velrod/apps/server/internal/templates"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

// ListTemplates returns the catalog's templates, of one category or all.
func (s *server) ListTemplates(_ context.Context, req ListTemplatesRequestObject) (ListTemplatesResponseObject, error) {
	list := templates.List(string(valueOr(req.Params.Category, "")))
	out := make([]Template, len(list))
	for i, t := range list {
		versions := make([]string, len(t.Versions))
		for j, v := range t.Versions {
			versions[j] = v.Series
		}
		out[i] = Template{ID: t.ID, Category: TemplateCategory(t.Category), Name: t.Name, Summary: t.Summary, Versions: versions, ServiceName: t.Services[0].Name}
	}
	return ListTemplates200JSONResponse{Items: out}, nil
}

// CreateFromTemplate adds a template's services to the project, staged.
func (s *server) CreateFromTemplate(ctx context.Context, req CreateFromTemplateRequestObject) (CreateFromTemplateResponseObject, error) {
	b := req.Body
	from := services.FromTemplate{Template: b.Template, Series: valueOr(b.Version, ""), Name: valueOr(b.Name, "")}
	if v := b.Volume; v != nil {
		from.Volume = volumes.New{Node: v.NodeID, Class: valueOr(v.StorageClass, ""), SizeGiB: valueOr(v.SizeGiB, 0)}
	}
	list, err := s.Services.CreateFrom(ctx, req.ProjectID, from)
	if p, ok := invalidProblem("Invalid template", err); ok {
		return CreateFromTemplate400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	switch {
	case errors.Is(err, services.ErrTemplateNotFound):
		p := problem(http.StatusBadRequest, "Invalid template", "No template has this ID.")
		p.Errors = &[]FieldError{{Field: "template", Message: "doesn't match any template"}}
		return CreateFromTemplate400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	case errors.Is(err, services.ErrProjectNotFound):
		return CreateFromTemplate404ApplicationProblemPlusJSONResponse{projectNotFound()}, nil
	case errors.Is(err, services.ErrNameTaken):
		return CreateFromTemplate409ApplicationProblemPlusJSONResponse{serviceNameTaken()}, nil
	case errors.Is(err, services.ErrDeleting):
		return CreateFromTemplate409ApplicationProblemPlusJSONResponse{projectDeleting()}, nil
	case err != nil:
		return nil, err
	}
	return CreateFromTemplate201JSONResponse{Items: toAPIServices(list)}, nil
}

// RevealConnection returns how to connect to a database, for those who may deploy it.
func (s *server) RevealConnection(ctx context.Context, req RevealConnectionRequestObject) (RevealConnectionResponseObject, error) {
	c, err := s.Services.Connection(ctx, req.ServiceID)
	switch {
	case errors.Is(err, services.ErrNotFound):
		return RevealConnection404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrNotDatabase):
		return RevealConnection409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(
			problem(http.StatusConflict, "Not a database", "Velrod only knows how to connect to databases made from its templates."))}, nil
	case err != nil:
		return nil, err
	}
	out := DatabaseConnection{Host: c.Host, Port: c.Port, User: c.User, Password: c.Password, Name: omitEmpty(c.Name), URL: c.URL, Authority: omitEmpty(c.Authority)}
	if len(c.Outside) > 0 {
		out.Outside = &c.Outside
	}
	return RevealConnection200JSONResponse(out), nil
}

// toAPIDatabase is what a service with the settings is when it's a database Velrod made, nil otherwise.
func toAPIDatabase(s services.Settings) *ServiceDatabase {
	d := s.Database()
	if d == nil {
		return nil
	}
	t, _ := templates.Get(s.Origin.Template)
	return &ServiceDatabase{Template: t.ID, Kind: t.Name, Version: s.Origin.Series, URLVariable: d.URL, SecurePort: d.Outside.Port, FixedVariables: orEmpty(d.Fixed)}
}
