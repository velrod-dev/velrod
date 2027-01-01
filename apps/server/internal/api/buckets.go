package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/services"
)

// RevealBucketConnection returns how to connect to a bucket, for those who may deploy it.
func (s *server) RevealBucketConnection(ctx context.Context, req RevealBucketConnectionRequestObject) (RevealBucketConnectionResponseObject, error) {
	c, err := s.Services.BucketConnection(ctx, req.ServiceID)
	switch {
	case errors.Is(err, services.ErrNotFound):
		return RevealBucketConnection404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrNotBucket):
		return RevealBucketConnection409ApplicationProblemPlusJSONResponse{notBucket()}, nil
	case err != nil:
		return nil, err
	}
	return RevealBucketConnection200JSONResponse{Bucket: c.Bucket, Endpoint: c.Endpoint, PublicEndpoint: omitEmpty(c.PublicEndpoint), Region: c.Region,
		AccessKeyID: c.KeyID, SecretAccessKey: c.Secret}, nil
}

// RotateBucketKey gives the bucket's draft a new key.
func (s *server) RotateBucketKey(ctx context.Context, req RotateBucketKeyRequestObject) (RotateBucketKeyResponseObject, error) {
	svc, err := s.Services.RotateKey(ctx, req.ServiceID)
	switch {
	case errors.Is(err, services.ErrNotFound):
		return RotateBucketKey404ApplicationProblemPlusJSONResponse{serviceNotFound()}, nil
	case errors.Is(err, services.ErrDeleting):
		return RotateBucketKey409ApplicationProblemPlusJSONResponse{serviceDeleting()}, nil
	case errors.Is(err, services.ErrNotBucket):
		return RotateBucketKey409ApplicationProblemPlusJSONResponse{notBucket()}, nil
	case err != nil:
		return nil, err
	}
	return RotateBucketKey200JSONResponse(toAPIService(svc)), nil
}

// RevokeOldBucketKeys has the bucket take its current key alone.
func (s *server) RevokeOldBucketKeys(ctx context.Context, req RevokeOldBucketKeysRequestObject) (RevokeOldBucketKeysResponseObject, error) {
	svc, err := s.Operator.RevokeOldKeys(ctx, req.ServiceID)
	if errors.Is(err, services.ErrNotBucket) {
		return RevokeOldBucketKeys409ApplicationProblemPlusJSONResponse{notBucket()}, nil
	}
	if p, ok := operationProblem(err); ok {
		return p, nil
	}
	if err != nil {
		return nil, err
	}
	return RevokeOldBucketKeys200JSONResponse(toAPIService(svc)), nil
}

func (p operationRefused) VisitRevokeOldBucketKeysResponse(w http.ResponseWriter) error {
	return p.write(w)
}

func notBucket() ConflictApplicationProblemPlusJSONResponse {
	return ConflictApplicationProblemPlusJSONResponse(
		problem(http.StatusConflict, "Not a bucket", "Velrod only knows the keys of buckets it made."))
}

func bucketVariables() ConflictApplicationProblemPlusJSONResponse {
	return ConflictApplicationProblemPlusJSONResponse(
		problem(http.StatusConflict, "A bucket's variables", "They're how the bucket is reached, so only Velrod changes them. Rotate its key for a new one."))
}

// toAPIBucket is what a service that's a bucket holds, nil for one that isn't.
func toAPIBucket(svc services.Service) *ServiceBucket {
	if svc.Settings.Bucket() == nil {
		return nil
	}
	u := svc.Bucket
	if u == nil {
		return &ServiceBucket{OldKeyUsers: []uuid.UUID{}}
	}
	return &ServiceBucket{Usage: &BucketUsage{Objects: u.Objects, Bytes: u.Bytes, ReadAt: u.ReadAt}, OldKeys: len(u.OldKeys), OldKeyUsers: orEmpty(u.OldKeyUsers)}
}
