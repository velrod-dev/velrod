package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/setup"
)

// GetCertificates reads when the cluster's certificates expire, as Velrod last read them.
func (s *server) GetCertificates(ctx context.Context, req GetCertificatesRequestObject) (GetCertificatesResponseObject, error) {
	c, err := s.Certificates.Get(ctx, req.ClusterID)
	if errors.Is(err, setup.ErrClusterNotFound) {
		return GetCertificates404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetCertificates200JSONResponse(toAPICertificates(c)), nil
}

// RenewCertificates queues a run that renews the cluster's certificates.
func (s *server) RenewCertificates(ctx context.Context, req RenewCertificatesRequestObject) (RenewCertificatesResponseObject, error) {
	conflict := func(title, detail string) (RenewCertificatesResponseObject, error) {
		return RenewCertificates409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}, nil
	}
	err := s.Certificates.Renew(ctx, req.ClusterID)
	switch {
	case errors.Is(err, setup.ErrClusterNotFound):
		return RenewCertificates404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, setup.ErrClusterNotSetUp):
		return conflict("Not set up", "The cluster isn't set up, so it has no certificates to renew.")
	case errors.Is(err, setup.ErrNoneRenewable):
		return conflict("Can't renew them", "The keys that sign the cluster's certificates aren't on its control plane. Renew them where those are kept.")
	case err != nil:
		return nil, err
	}
	c, err := s.Certificates.Get(ctx, req.ClusterID)
	if err != nil {
		return nil, err
	}
	return RenewCertificates202JSONResponse(toAPICertificates(c)), nil
}

func toAPICertificates(c setup.ClusterCertificates) ClusterCertificates {
	out := ClusterCertificates{ReadAt: timeOrNil(c.ReadAt), Problem: omitEmpty(c.Problem),
		Certificates: toAPICertificateList(c.Certificates), Authorities: toAPICertificateList(c.Authorities)}
	if c.Run != nil {
		run := toAPISetup(*c.Run)
		out.Run = &run
	}
	return out
}

func toAPICertificateList(list []setup.Certificate) []ClusterCertificate {
	out := make([]ClusterCertificate, len(list))
	for i, c := range list {
		out[i] = ClusterCertificate{Name: c.Name, ExpiresAt: c.ExpiresAt, External: c.External}
	}
	return out
}
