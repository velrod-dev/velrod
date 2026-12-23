package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/domains"
)

// DomainStore keeps services' domains, and the ones clusters generate names under.
type DomainStore interface {
	Add(ctx context.Context, serviceID uuid.UUID, n domains.New) (domains.Domain, error)
	SetPort(ctx context.Context, id uuid.UUID, port int) (domains.Domain, error)
	Check(ctx context.Context, id uuid.UUID) (domains.Domain, error)
	Remove(ctx context.Context, id uuid.UUID) error
	Base(ctx context.Context, clusterID uuid.UUID) (domains.Base, error)
	SetBase(ctx context.Context, clusterID uuid.UUID, domain string, c domains.Certificate) error
}

// AddDomain gives the service a domain.
func (s *server) AddDomain(ctx context.Context, req AddDomainRequestObject) (AddDomainResponseObject, error) {
	b := req.Body
	d, err := s.Domains.Add(ctx, req.ServiceID, domains.New{
		Hostname: valueOr(b.Hostname, ""), Port: valueOr(b.Port, 0), Certificate: domains.Certificate(valueOr(b.Certificate, DomainCertificate(domains.Public))),
	})
	if p, ok := invalidProblem("Invalid domain", err); ok {
		return AddDomain400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if p, ok := domainConflict(err); ok {
		return AddDomain409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, domains.ErrServiceNotFound) {
		return AddDomain404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return AddDomain201JSONResponse(toAPIDomain(d)), nil
}

// UpdateDomain has the domain lead to another port of its service.
func (s *server) UpdateDomain(ctx context.Context, req UpdateDomainRequestObject) (UpdateDomainResponseObject, error) {
	d, err := s.Domains.SetPort(ctx, req.DomainID, valueOr(req.Body.Port, 0))
	if p, ok := invalidProblem("Invalid domain", err); ok {
		return UpdateDomain400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if p, ok := domainConflict(err); ok {
		return UpdateDomain409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, domains.ErrNotFound) {
		return UpdateDomain404ApplicationProblemPlusJSONResponse{domainNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return UpdateDomain200JSONResponse(toAPIDomain(d)), nil
}

// CheckDomain has the domain's DNS looked up again.
func (s *server) CheckDomain(ctx context.Context, req CheckDomainRequestObject) (CheckDomainResponseObject, error) {
	d, err := s.Domains.Check(ctx, req.DomainID)
	if p, ok := domainConflict(err); ok {
		return CheckDomain409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, domains.ErrNotFound) {
		return CheckDomain404ApplicationProblemPlusJSONResponse{domainNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return CheckDomain202JSONResponse(toAPIDomain(d)), nil
}

// RemoveDomain takes the domain from its service.
func (s *server) RemoveDomain(ctx context.Context, req RemoveDomainRequestObject) (RemoveDomainResponseObject, error) {
	err := s.Domains.Remove(ctx, req.DomainID)
	if p, ok := domainConflict(err); ok {
		return RemoveDomain409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, domains.ErrNotFound) {
		return RemoveDomain404ApplicationProblemPlusJSONResponse{domainNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return RemoveDomain204Response{}, nil
}

// SetBaseDomain has the cluster's generated names go under a domain.
func (s *server) SetBaseDomain(ctx context.Context, req SetBaseDomainRequestObject) (SetBaseDomainResponseObject, error) {
	// Only removeBaseDomain takes it away
	if req.Body.Domain == "" {
		p := problem(http.StatusBadRequest, "Invalid base domain", "Some fields are invalid.")
		p.Errors = &[]FieldError{{Field: "domain", Message: "must be a domain, such as apps.example.com"}}
		return SetBaseDomain400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	err := s.Domains.SetBase(ctx, req.ClusterID, req.Body.Domain, domains.Certificate(req.Body.Certificate))
	if p, ok := invalidProblem("Invalid base domain", err); ok {
		return SetBaseDomain400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if p, ok := domainConflict(err); ok {
		return SetBaseDomain409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, domains.ErrClusterNotFound) {
		return SetBaseDomain404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	g, err := s.gateway(ctx, req.ClusterID)
	if err != nil {
		return nil, err
	}
	return SetBaseDomain200JSONResponse(g), nil
}

// RemoveBaseDomain takes the cluster's base domain away, and the names under it.
func (s *server) RemoveBaseDomain(ctx context.Context, req RemoveBaseDomainRequestObject) (RemoveBaseDomainResponseObject, error) {
	err := s.Domains.SetBase(ctx, req.ClusterID, "", "")
	if p, ok := domainConflict(err); ok {
		return RemoveBaseDomain409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, domains.ErrClusterNotFound) {
		return RemoveBaseDomain404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	g, err := s.gateway(ctx, req.ClusterID)
	if err != nil {
		return nil, err
	}
	return RemoveBaseDomain200JSONResponse(g), nil
}

// domainConflict says what keeps a domain from being added or changed now.
func domainConflict(err error) (Problem, bool) {
	conflict := func(title, detail string) (Problem, bool) { return problem(http.StatusConflict, title, detail), true }
	if taken, ok := errors.AsType[*domains.TakenError](err); ok {
		return conflict("Domain taken", taken.Hostname+" leads to "+taken.Service+" in "+taken.Project+" already. Remove it there first.")
	}
	switch {
	case errors.Is(err, domains.ErrNoPublicTraffic):
		return conflict("No public traffic", "The cluster takes no public traffic, which domains need. Turn it on in the cluster's operations first.")
	case errors.Is(err, domains.ErrNoBaseDomain):
		return conflict("No base domain", "The cluster has no base domain to generate a name under. Set one in the cluster's operations, or add a domain of your own.")
	case errors.Is(err, domains.ErrDeleting):
		return conflict("Being deleted", "The service or its project is being deleted, so its domains go with it.")
	}
	return Problem{}, false
}

func domainNotFound() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Domain not found", "No domain has this ID."))
}

func toAPIDomains(list []domains.Domain) []Domain {
	out := make([]Domain, len(list))
	for i, d := range list {
		out[i] = toAPIDomain(d)
	}
	return out
}

func toAPIDomain(d domains.Domain) Domain {
	out := Domain{
		ID: d.ID, ServiceID: d.ServiceID, Hostname: d.Hostname, Generated: d.Generated, Certificate: DomainCertificate(d.Certificate),
		Status: DomainStatus(d.Status), Message: d.Message, Records: toAPIRecords(d.Records), DNS: toAPIDNS(d.DNS),
		ExpiresAt: d.ExpiresAt, CreatedAt: d.CreatedAt, CreatedBy: requestedBy(d.CreatedBy),
	}
	if d.Port != 0 {
		out.Port = &d.Port
	}
	return out
}

func toAPIRecords(list []domains.Record) []DNSRecord {
	out := make([]DNSRecord, len(list))
	for i, r := range list {
		out[i] = DNSRecord{Type: r.Type, Name: r.Name, Value: r.Value}
	}
	return out
}

func toAPIDNS(d *domains.DNS) *DomainDNS {
	if d == nil {
		return nil
	}
	return &DomainDNS{Leads: DomainDNSLeads(d.Leads), Addresses: addressStrings(d.Addresses), Message: omitEmpty(d.Message), CheckedAt: d.CheckedAt}
}
