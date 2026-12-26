// Package api serves Velrod's HTTP API, as described by packages/api/openapi.yaml.
package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/connect"
	"github.com/velrod-dev/velrod/apps/server/internal/deletion"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/precheck"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/rollback"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
	"github.com/velrod-dev/velrod/apps/server/internal/scope"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
	"github.com/velrod-dev/velrod/apps/server/internal/sshkeys"
	"github.com/velrod-dev/velrod/apps/server/internal/users"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
	"github.com/velrod-dev/velrod/apps/server/internal/volumes"
)

const (
	shutdownTimeout  = 10 * time.Second
	readinessTimeout = 2 * time.Second
)

// Pinger reports whether a dependency, such as the database pool, is reachable.
type Pinger interface {
	Ping(ctx context.Context) error
}

// ClusterStore stores clusters with their nodes.
type ClusterStore interface {
	Create(ctx context.Context, n clusters.New) (clusters.Cluster, error)
	Get(ctx context.Context, id uuid.UUID) (clusters.Cluster, error)
	List(ctx context.Context) ([]clusters.Cluster, error)
}

// NodeStore stores the nodes Velrod reaches over SSH.
type NodeStore interface {
	AddWorker(ctx context.Context, n nodes.New) (nodes.Node, error)
	Get(ctx context.Context, id uuid.UUID) (nodes.Node, error)
	List(ctx context.Context) ([]nodes.Node, error)
}

// SSHKeyStore reads Velrod's own SSH key.
type SSHKeyStore interface {
	Get(ctx context.Context) (sshkeys.Key, error)
}

// PrecheckStore queues runs of the checks on a cluster's nodes, and reads their results and logs.
type PrecheckStore interface {
	Start(ctx context.Context, clusterID uuid.UUID) (precheck.Run, error)
	StartNode(ctx context.Context, nodeID uuid.UUID) (precheck.Run, error)
	StartFixes(ctx context.Context, runID uuid.UUID, picks []precheck.FixPick) (precheck.Run, error)
	Latest(ctx context.Context, clusterID uuid.UUID) (precheck.Run, error)
	LatestNode(ctx context.Context, nodeID uuid.UUID) (precheck.Run, error)
	Status(ctx context.Context, runID uuid.UUID) (precheck.RunStatus, error)
	Logs(ctx context.Context, runID uuid.UUID, after int64, limit int) ([]precheck.LogLine, error)
	StartRollback(ctx context.Context, clusterID uuid.UUID, undoFixes bool) (rollback.Rollback, error)
	StartNodeRollback(ctx context.Context, nodeID uuid.UUID, undoFixes bool) (rollback.Rollback, error)
	AppliedFixes(ctx context.Context, clusterID uuid.UUID) ([]precheck.AppliedFix, error)
	AppliedNodeFixes(ctx context.Context, nodeID uuid.UUID) ([]precheck.AppliedFix, error)
}

// SetupStore queues setups of a cluster's nodes and rollbacks of them, and reads their stages and logs.
type SetupStore interface {
	Start(ctx context.Context, clusterID uuid.UUID) (setup.Run, error)
	StartNode(ctx context.Context, nodeID uuid.UUID) (setup.Run, error)
	Latest(ctx context.Context, clusterID uuid.UUID) (setup.Run, error)
	LatestNode(ctx context.Context, nodeID uuid.UUID) (setup.Run, error)
	Status(ctx context.Context, runID uuid.UUID) (setup.RunStatus, error)
	Logs(ctx context.Context, runID uuid.UUID, after int64, limit int) ([]runlog.Line, error)
	StartRollback(ctx context.Context, clusterID uuid.UUID) (rollback.Rollback, error)
	StartNodeRollback(ctx context.Context, nodeID uuid.UUID) (rollback.Rollback, error)
}

// DeletionStore deletes clusters, rolling back what Velrod changed on their nodes first if asked.
type DeletionStore interface {
	Delete(ctx context.Context, clusterID uuid.UUID, rollBack bool) (*rollback.Rollback, error)
	DeleteNode(ctx context.Context, nodeID uuid.UUID, rollBack bool) (*rollback.Rollback, error)
}

// RollbackStore reads rollbacks of any step, and their logs.
type RollbackStore interface {
	Latest(ctx context.Context, clusterID uuid.UUID) (rollback.Rollback, error)
	LatestNode(ctx context.Context, nodeID uuid.UUID) (rollback.Rollback, error)
	Status(ctx context.Context, id uuid.UUID) (rollback.Status, error)
	Logs(ctx context.Context, id uuid.UUID, after int64, limit int) ([]runlog.Line, error)
}

// Connector reads clusters Velrod didn't create from their control planes, and logs in to their nodes to connect them.
type Connector interface {
	Discover(ctx context.Context, login remote.Target) (connect.Found, error)
	Connect(ctx context.Context, n clusters.New) (clusters.New, error)
}

// UpgradeStore plans upgrades of clusters' Kubernetes, queues them and their rollbacks, and reads them.
type UpgradeStore interface {
	Plan(ctx context.Context, clusterID uuid.UUID) (setup.UpgradePlan, error)
	Start(ctx context.Context, clusterID uuid.UUID, mode setup.UpgradeMode) (setup.UpgradeRun, error)
	Latest(ctx context.Context, clusterID uuid.UUID) (setup.UpgradeRun, error)
	StartRollback(ctx context.Context, clusterID uuid.UUID) (rollback.Rollback, error)
}

// CertificateStore reads when clusters' certificates expire, and queues what renews them.
type CertificateStore interface {
	Get(ctx context.Context, clusterID uuid.UUID) (setup.ClusterCertificates, error)
	FirstExpiry(ctx context.Context, clusterIDs []uuid.UUID) (map[uuid.UUID]time.Time, error)
	Renew(ctx context.Context, clusterID uuid.UUID) error
}

// GatewayStore plans how public traffic reaches clusters, queues what changes it, and reads it.
type GatewayStore interface {
	Get(ctx context.Context, clusterID uuid.UUID) (setup.Gateway, error)
	Plan(ctx context.Context, clusterID uuid.UUID) (setup.GatewayPlan, error)
	Change(ctx context.Context, clusterID uuid.UUID, nodeIDs []uuid.UUID) error
}

// FirstAdminStore creates the first account, an admin, for whoever has the setup code from the API's log.
type FirstAdminStore interface {
	Needed(ctx context.Context) (bool, error)
	Check(ctx context.Context, code string) error
	Create(ctx context.Context, code string, n users.New) (users.Session, error)
}

// SessionStore starts, reads and ends the sessions people are signed in with.
type SessionStore interface {
	StartSession(ctx context.Context, c users.Credential) (users.Session, error)
	SessionUser(ctx context.Context, token string) (users.User, error)
	EndSession(ctx context.Context, token string) error
}

// UserStore keeps accounts and invitations, for admins to manage and invited people to join with.
type UserStore interface {
	Users(ctx context.Context) ([]users.User, error)
	ChangeRole(ctx context.Context, id uuid.UUID, role users.Role) (users.User, error)
	Remove(ctx context.Context, id uuid.UUID) error
	Invite(ctx context.Context, by uuid.UUID, n users.NewInvite) (users.Invite, string, error)
	Invites(ctx context.Context) ([]users.Invite, error)
	Withdraw(ctx context.Context, id uuid.UUID) error
	OpenInvite(ctx context.Context, token string) (users.Invite, error)
	Join(ctx context.Context, token string, j users.Joining) (users.Session, error)
	ChangePassword(ctx context.Context, c users.Credential, password, keep string) error
	MakeResetLink(ctx context.Context, id uuid.UUID) (users.Reset, string, error)
	OpenReset(ctx context.Context, token string) (users.Reset, error)
	ResetPassword(ctx context.Context, token, password string) (users.Session, error)
}

// Credentials checks people's email and password, throttling each email's attempts.
type Credentials interface {
	Check(ctx context.Context, email, password string) (users.Credential, error)
}

// Stores are what the API reads and writes.
type Stores struct {
	DB           Pinger
	Clusters     ClusterStore
	Nodes        NodeStore
	SSHKeys      SSHKeyStore
	Prechecks    PrecheckStore
	Setups       SetupStore
	Rollbacks    RollbackStore
	Deletions    DeletionStore
	Connector    Connector
	Upgrades     UpgradeStore
	Certificates CertificateStore
	Gateways     GatewayStore
	Domains      DomainStore
	FirstAdmin   FirstAdminStore
	Sessions     SessionStore
	Credentials  Credentials
	Users        UserStore
	Metrics      MetricsStore
	Projects     ProjectStore
	Services     ServiceStore
	Volumes      VolumeStore
	VolumeKeeper VolumeKeeper
	Images       ImageReader
	AppLogs      AppLogTailer
	Operator     ServiceOperator
}

// server implements the operations of the OpenAPI contract.
type server struct {
	Stores
}

var _ StrictServerInterface = (*server)(nil)

// GetLiveness reports that the process is up, regardless of its dependencies.
func (s *server) GetLiveness(context.Context, GetLivenessRequestObject) (GetLivenessResponseObject, error) {
	return GetLiveness200TextResponse("ok"), nil
}

// GetReadiness reports whether the process can do useful work, which needs the database.
func (s *server) GetReadiness(ctx context.Context, _ GetReadinessRequestObject) (GetReadinessResponseObject, error) {
	ctx, cancel := context.WithTimeout(ctx, readinessTimeout)
	defer cancel()
	if err := s.DB.Ping(ctx); err != nil {
		slog.Warn("readiness check failed", "err", err)
		return GetReadiness503TextResponse("database unavailable"), nil
	}
	return GetReadiness200TextResponse("ok"), nil
}

// Defaults the contract (packages/api/openapi.yaml) gives optional fields
const (
	defaultKubernetesVersion = N137
	defaultContainerRuntime  = Containerd
	defaultPodNetworkCIDR    = "10.244.0.0/16"
	defaultServiceCIDR       = "10.96.0.0/12"
	defaultDNSDomain         = "cluster.local"
	defaultSSHPort           = 22
)

// valueOr returns *p, or def when the client left the field out.
func valueOr[T any](p *T, def T) T {
	if p == nil {
		return def
	}
	return *p
}

// ListClusters returns every cluster with its nodes, oldest first.
func (s *server) ListClusters(ctx context.Context, _ ListClustersRequestObject) (ListClustersResponseObject, error) {
	list, err := s.Clusters.List(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]Cluster, len(list))
	for i, c := range list {
		items[i] = toAPICluster(c)
	}
	return ListClusters200JSONResponse{Items: items}, nil
}

// CreateCluster validates and stores a new cluster with all its nodes.
func (s *server) CreateCluster(ctx context.Context, req CreateClusterRequestObject) (CreateClusterResponseObject, error) {
	b := req.Body
	n := clusters.New{
		Name:                   b.Name,
		KubernetesVersion:      string(valueOr(b.KubernetesVersion, defaultKubernetesVersion)),
		ContainerRuntime:       clusters.Runtime(valueOr(b.ContainerRuntime, defaultContainerRuntime)),
		CNI:                    clusters.CNI(b.Cni),
		PodNetworkCIDR:         valueOr(b.PodNetworkCidr, defaultPodNetworkCIDR),
		ServiceCIDR:            valueOr(b.ServiceCidr, defaultServiceCIDR),
		DNSDomain:              valueOr(b.DNSDomain, defaultDNSDomain),
		ControlPlaneEndpoint:   valueOr(b.ControlPlaneEndpoint, ""),
		ScheduleOnControlPlane: valueOr(b.ScheduleOnControlPlane, false),
		KubectlForSSHUser:      valueOr(b.KubectlForSSHUser, false),
	}
	for _, node := range b.Nodes {
		n.Nodes = append(n.Nodes, nodes.New{
			Role:       nodes.Role(node.Role),
			Name:       node.Name,
			Address:    node.Address,
			SSHPort:    valueOr(node.SSHPort, defaultSSHPort),
			SSHUser:    node.SSHUser,
			InternalIP: valueOr(node.InternalIP, ""),
		})
	}

	c, err := s.Clusters.Create(ctx, n)
	if p, ok := invalidProblem("Invalid cluster", err); ok {
		return CreateCluster400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if conflict, ok := clusterConflict(err); ok {
		p := problem(http.StatusConflict, "Cluster clashes with existing data", err.Error())
		p.Errors = &[]FieldError{conflict}
		return CreateCluster409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	// The cluster exists either way; without a run, people can start one themselves
	if _, err := s.Prechecks.Start(ctx, c.ID); err != nil {
		slog.Error("couldn't start checking a new cluster's nodes", "cluster", c.ID, "err", err)
	}
	return CreateCluster201JSONResponse(toAPICluster(c)), nil
}

// GetCluster returns one cluster with its nodes.
func (s *server) GetCluster(ctx context.Context, req GetClusterRequestObject) (GetClusterResponseObject, error) {
	c, err := s.Clusters.Get(ctx, req.ClusterID)
	if errors.Is(err, clusters.ErrNotFound) {
		return GetCluster404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetCluster200JSONResponse(toAPICluster(c)), nil
}

// DeleteCluster deletes the cluster, or queues the rollbacks that delete it once they've undone what Velrod changed
// on its nodes.
func (s *server) DeleteCluster(ctx context.Context, req DeleteClusterRequestObject) (DeleteClusterResponseObject, error) {
	r, err := s.Deletions.Delete(ctx, req.ClusterID, req.Params.RollBack != nil && *req.Params.RollBack)
	conflict := func(title, detail string) DeleteClusterResponseObject {
		return DeleteCluster409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, deletion.ErrClusterNotFound):
		return DeleteCluster404ApplicationProblemPlusJSONResponse{clusterNotFound()}, nil
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "The cluster's nodes are being checked. Delete it once that's over."), nil
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "The cluster is being set up. Delete it once that's over."), nil
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Rolling back", "The cluster is being rolled back. Delete it once that's over, unless the rollback deletes it already."), nil
	case err != nil:
		return nil, err
	case r == nil:
		return DeleteCluster204Response{}, nil
	}
	return DeleteCluster202JSONResponse(toAPIRollback(*r)), nil
}

func clusterNotFound() NotFoundApplicationProblemPlusJSONResponse {
	return NotFoundApplicationProblemPlusJSONResponse(problem(http.StatusNotFound, "Cluster not found", "No cluster has this ID."))
}

// clusterConflict names the field that clashes with an existing cluster or node.
func clusterConflict(err error) (FieldError, bool) {
	if errors.Is(err, clusters.ErrNameTaken) {
		return FieldError{Field: "name", Message: "is already used by another cluster"}, true
	}
	if nodeErr, ok := errors.AsType[*clusters.NodeError](err); ok && errors.Is(nodeErr, nodes.ErrAddressTaken) {
		field := fmt.Sprintf("nodes[%d].address", nodeErr.Index)
		return FieldError{Field: field, Message: "is already used by another node on the same SSH port"}, true
	}
	return FieldError{}, false
}

// GetNode returns one node, with its status.
func (s *server) GetNode(ctx context.Context, req GetNodeRequestObject) (GetNodeResponseObject, error) {
	n, err := s.Nodes.Get(ctx, req.NodeID)
	if errors.Is(err, nodes.ErrNotFound) {
		return GetNode404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	}
	if err != nil {
		return nil, err
	}
	return GetNode200JSONResponse(toAPINode(n)), nil
}

// DeleteNode removes a worker, or queues the rollbacks that remove it once they've taken it out of the cluster and
// undone what Velrod changed on it.
func (s *server) DeleteNode(ctx context.Context, req DeleteNodeRequestObject) (DeleteNodeResponseObject, error) {
	r, err := s.Deletions.DeleteNode(ctx, req.NodeID, req.Params.RollBack != nil && *req.Params.RollBack)
	conflict := func(title, detail string) DeleteNodeResponseObject {
		return DeleteNode409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(problem(http.StatusConflict, title, detail))}
	}
	switch {
	case errors.Is(err, deletion.ErrNodeNotFound):
		return DeleteNode404ApplicationProblemPlusJSONResponse{nodeNotFound()}, nil
	case errors.Is(err, deletion.ErrControlPlane):
		return conflict("Control plane", "The cluster runs on its control plane, so it goes only with the cluster. Delete the cluster instead."), nil
	case errors.Is(err, scope.ErrChecking):
		return conflict("Checking", "The node, or its whole cluster, is being checked. Remove it once that's over."), nil
	case errors.Is(err, scope.ErrSettingUp):
		return conflict("Setting up", "The node, or its whole cluster, is being set up. Remove it once that's over."), nil
	case errors.Is(err, scope.ErrRollingBack):
		return conflict("Rolling back", "The node, or its whole cluster, is being rolled back. Remove it once that's over, unless the rollback removes it already."), nil
	case err != nil:
		return nil, err
	case r == nil:
		return DeleteNode204Response{}, nil
	}
	return DeleteNode202JSONResponse(toAPIRollback(*r)), nil
}

// CreateNode validates and records a new worker in an existing cluster.
func (s *server) CreateNode(ctx context.Context, req CreateNodeRequestObject) (CreateNodeResponseObject, error) {
	b := req.Body
	n := nodes.New{
		ClusterID:  b.ClusterID,
		Name:       b.Name,
		Address:    b.Address,
		SSHPort:    valueOr(b.SSHPort, defaultSSHPort),
		SSHUser:    b.SSHUser,
		InternalIP: valueOr(b.InternalIP, ""),
	}

	created, err := s.Nodes.AddWorker(ctx, n)
	if errors.Is(err, nodes.ErrClusterNotFound) {
		p := problem(http.StatusBadRequest, "Invalid node", "The cluster doesn't exist.")
		p.Errors = &[]FieldError{{Field: "clusterId", Message: "doesn't match any cluster"}}
		return CreateNode400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if p, ok := invalidProblem("Invalid node", err); ok {
		return CreateNode400ApplicationProblemPlusJSONResponse{BadRequestApplicationProblemPlusJSONResponse(p)}, nil
	}
	if conflict, ok := nodeConflict(err); ok {
		p := problem(http.StatusConflict, "Node already exists", err.Error())
		p.Errors = &[]FieldError{conflict}
		return CreateNode409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, nodes.ErrSetupUnfinished) {
		p := problem(http.StatusConflict, "Setup unfinished", "The cluster's setup is under way, failed or was rolled back part way, "+
			"so a worker added now would be part of neither it nor a cluster that's set up. Add the worker once the setup is done, "+
			"or once it's rolled back.")
		p.Errors = &[]FieldError{{Field: "clusterId", Message: "has a setup that hasn't finished. Add the worker once it's done, or rolled back"}}
		return CreateNode409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if errors.Is(err, scope.ErrRollingBack) {
		p := rollingBack()
		p.Errors = &[]FieldError{{Field: "clusterId", Message: "is being rolled back. Add the worker once that's over"}}
		return CreateNode409ApplicationProblemPlusJSONResponse{ConflictApplicationProblemPlusJSONResponse(p)}, nil
	}
	if err != nil {
		return nil, err
	}
	// A worker of a cluster that's set up joins it on its own, starting with its checks; otherwise the cluster's cover it
	if _, err := s.Prechecks.StartNode(ctx, created.ID); err != nil && !errors.Is(err, precheck.ErrNotSetUp) {
		slog.Error("couldn't start checking a node joining a cluster", "node", created.ID, "err", err)
	}
	return CreateNode201JSONResponse(toAPINode(created)), nil
}

// invalidProblem turns a *validation.Error into a 400 problem listing every invalid field.
func invalidProblem(title string, err error) (Problem, bool) {
	invalid, ok := errors.AsType[*validation.Error](err)
	if !ok {
		return Problem{}, false
	}
	fields := make([]FieldError, len(invalid.Fields))
	for i, f := range invalid.Fields {
		fields[i] = FieldError{Field: f.Field, Message: f.Message}
	}
	p := problem(http.StatusBadRequest, title, "Some fields are invalid.")
	p.Errors = &fields
	return p, true
}

// nodeConflict names the field that clashes with an existing node, so a form can mark it.
// Like validation messages, the message reads as a continuation of the field's name.
func nodeConflict(err error) (FieldError, bool) {
	switch {
	case errors.Is(err, nodes.ErrNameTaken):
		return FieldError{Field: "name", Message: "is already used by another node in this cluster"}, true
	case errors.Is(err, nodes.ErrAddressTaken):
		return FieldError{Field: "address", Message: "is already used by another node on the same SSH port"}, true
	}
	return FieldError{}, false
}

// GetSSHKey returns the public half of Velrod's SSH key, for users to add to their nodes.
func (s *server) GetSSHKey(ctx context.Context, _ GetSSHKeyRequestObject) (GetSSHKeyResponseObject, error) {
	// The api creates the key before it starts serving, so a missing key is a server error
	k, err := s.SSHKeys.Get(ctx)
	if err != nil {
		return nil, err
	}
	return GetSSHKey200JSONResponse{PublicKey: k.PublicKey, Fingerprint: k.Fingerprint, CreatedAt: k.CreatedAt}, nil
}

func toAPICluster(c clusters.Cluster) Cluster {
	out := Cluster{
		ID:                     c.ID,
		Name:                   c.Name,
		KubernetesVersion:      KubernetesVersion(c.KubernetesVersion),
		ContainerRuntime:       ContainerRuntime(c.ContainerRuntime),
		Cni:                    CNI(c.CNI),
		PodNetworkCidr:         c.PodNetworkCIDR.String(),
		ServiceCidr:            c.ServiceCIDR.String(),
		DNSDomain:              c.DNSDomain,
		ScheduleOnControlPlane: c.ScheduleOnControlPlane,
		KubectlForSSHUser:      c.KubectlForSSHUser,
		CreatedAt:              c.CreatedAt,
		Deleting:               c.Deleting,
		SetUp:                  c.SetUp,
		Connected:              c.Connected,
		Nodes:                  make([]Node, len(c.Nodes)),
	}
	if c.ControlPlaneEndpoint != "" {
		out.ControlPlaneEndpoint = &c.ControlPlaneEndpoint
	}
	for i, n := range c.Nodes {
		out.Nodes[i] = toAPINode(n)
	}
	if a := c.Activity; a != nil {
		out.Activity = &ClusterActivity{Kind: ClusterActivityKind(a.Kind), Status: SetupRunStatus(a.Status), NodeID: a.NodeID, ThenDelete: a.ThenDelete,
			ChecksFailed: a.ChecksFailed, FromRelease: a.FromRelease, ToRelease: a.ToRelease, CreatedAt: a.CreatedAt, FinishedAt: a.FinishedAt}
		if a.Step != nil {
			out.Activity.Step = new(RollbackStep(*a.Step))
		}
	}
	return out
}

func toAPINode(n nodes.Node) Node {
	out := Node{
		ID:          n.ID,
		ClusterID:   n.ClusterID,
		ClusterName: n.ClusterName,
		Role:        NodeRole(n.Role),
		Status:      NodeStatus(n.Status),
		Removing:    n.Removing,
		Connected:   n.Connected,
		Name:        n.Name,
		Address:     n.Address,
		SSHPort:     n.SSHPort,
		SSHUser:     n.SSHUser,
		// pgx returns times in the server's local zone; the API always speaks UTC
		CreatedAt: n.CreatedAt,
	}
	if n.InternalIP.IsValid() {
		ip := n.InternalIP.String()
		out.InternalIP = &ip
	}
	return out
}

func problem(status int, title, detail string) Problem {
	return Problem{Status: status, Title: title, Detail: &detail}
}

func writeProblem(w http.ResponseWriter, p Problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

// maxBodyBytes bounds a request body, far past any the dashboard sends.
const maxBodyBytes = 1 << 20

// HostsEnv names the hostnames the API answers at beyond localhost and IP addresses, comma-separated.
const HostsEnv = "VELROD_ALLOWED_HOSTS"

// NewHandler returns the HTTP handler with every operation of the contract registered, its API answering at localhost,
// IP addresses and hosts.
func NewHandler(stores Stores, dashboard http.Handler, hosts []string) http.Handler {
	return newHandler(&server{stores}, stores.Sessions, dashboard, hosts)
}

// clusterBusy is the conflict any operation that would change a cluster has with what's going on there, unless it says more
// of its own. It's empty for other errors.
func clusterBusy(err error) (title, detail string) {
	if held, ok := errors.AsType[*volumes.HeldError](err); ok {
		return "Holds volumes", fmt.Sprintf("%s %s on its disk, and would go with it. Delete %s first, under Settings in %s project, once no service uses %[3]s.", prose.JoinAnd(held.Volumes),
			prose.Agree(len(held.Volumes), "is", "are"), prose.Agree(len(held.Volumes), "it", "them"), prose.Agree(len(held.Volumes), "its", "their"))
	}
	switch {
	case errors.Is(err, scope.ErrChecking):
		return "Checking", "Nodes of the cluster are being checked. Try again once that's over."
	case errors.Is(err, scope.ErrSettingUp):
		return "Setting up", "Nodes of the cluster are being set up. Try again once that's over."
	case errors.Is(err, scope.ErrUpgrading):
		return "Upgrading", "The cluster is being upgraded. Try again once that's over."
	case errors.Is(err, scope.ErrChangingGateway):
		return "Changing public traffic", "How public traffic comes into the cluster is being changed. Try again once that's over."
	case errors.Is(err, setup.ErrOnlyWayIn):
		return "The only way in", "Public traffic comes into the cluster through this node alone. Pick another node for it first, or turn it off, under Public traffic in the cluster's Operations."
	case errors.Is(err, scope.ErrRenewing):
		return "Renewing certificates", "The cluster's certificates are being renewed. Try again once that's over, in a minute or so."
	case errors.Is(err, scope.ErrRollingBack):
		return "Rolling back", "The cluster is being rolled back. Try again once that's over."
	case errors.Is(err, scope.ErrDeploying):
		return "Deploying", "A service on the cluster is being deployed. Try again once that's over."
	}
	return "", ""
}

func newHandler(impl StrictServerInterface, sessions SessionStore, dashboard http.Handler, hosts []string) http.Handler {
	strict := NewStrictHandlerWithOptions(impl, []StrictMiddlewareFunc{authorize(sessions)}, StrictHTTPServerOptions{
		// Malformed requests, such as a body that isn't JSON; the message describes the client's input
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeProblem(w, problem(http.StatusRequestEntityTooLarge, "Request too large",
					fmt.Sprintf("A request body can have %d bytes at most.", maxBodyBytes)))
				return
			}
			writeProblem(w, problem(http.StatusBadRequest, "Malformed request", err.Error()))
		},
		// The generated default writes err.Error() to the client, which can leak internals
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, r *http.Request, err error) {
			if title, detail := clusterBusy(err); title != "" {
				writeProblem(w, problem(http.StatusConflict, title, detail))
				return
			}
			// Every operation that needs a session, or a permission, refuses a request without it alike
			if errors.Is(err, errNotSignedIn) {
				writeProblem(w, problem(http.StatusUnauthorized, "Sign in first", "No one is signed in, or the session ended. Sign in again."))
				return
			}
			if forbidden, ok := errors.AsType[*forbiddenError](err); ok {
				writeProblem(w, forbiddenProblem(forbidden.needs))
				return
			}
			slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
			writeProblem(w, problem(http.StatusInternalServerError, "Internal server error", "Something went wrong on the server."))
		},
	})
	mux := http.NewServeMux()
	// An API path no operation has is a problem like any other, never the dashboard's page
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeProblem(w, problem(http.StatusNotFound, "Not found", "No API operation has this path and method."))
	})
	if dashboard != nil {
		mux.Handle("/", dashboard)
	}
	return protect(HandlerWithOptions(strict, StdHTTPServerOptions{BaseRouter: mux}), hosts)
}

// protect refuses API requests a browser says another site made, other than following a link, so no other page the
// operator opens can make Velrod act. Clients that aren't browsers don't say, and pass. It also refuses requests for
// a host that isn't Velrod's, as a page whose DNS rebinds to Velrod's address makes.
func protect(next http.Handler, hosts []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Add("Vary", "Sec-Fetch-Site, Sec-Fetch-Mode, Sec-Fetch-Dest")
			// Answers say what's on someone's clusters, for whoever is signed in, so nothing between keeps them
			h.Set("Cache-Control", "no-store")
			// Signing in needs no session, so how much anyone can send is bounded before it's read
			r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
			if name := hostName(r.Host); !knownHost(name, hosts) {
				writeProblem(w, problem(http.StatusForbidden, "Unknown host",
					fmt.Sprintf("Velrod's API answers at localhost and IP addresses only. To reach it at %s, add that to %s.", name, HostsEnv)))
				return
			}
			if !sameOriginOrLink(r) {
				writeProblem(w, problem(http.StatusForbidden, "Cross-site request refused", "Velrod's API only takes requests from its own dashboard."))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hostName is the name or address in a request's Host, lowercase, without its port or a trailing dot.
func hostName(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
}

// knownHost is whether name is Velrod's where no other site's DNS can point it: localhost, an IP address, or one of hosts.
func knownHost(name string, hosts []string) bool {
	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}
	return name == "localhost" || strings.HasSuffix(name, ".localhost") || slices.Contains(hosts, name)
}

// sameOriginOrLink is whether a request came from Velrod's own pages, was typed in, or followed a link to an API URL.
func sameOriginOrLink(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "":
		// Browsers too old to say still send Origin when another page posts
		origin := r.Header.Get("Origin")
		u, err := url.Parse(origin)
		return origin == "" || err == nil && strings.EqualFold(u.Host, r.Host)
	case "same-origin", "none":
		return true
	}
	dest := r.Header.Get("Sec-Fetch-Dest")
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("Sec-Fetch-Mode") == "navigate" &&
		dest != "object" && dest != "embed"
}

// Serve listens on addr and serves handler over TLS with tlsConfig until ctx is cancelled, then shuts down gracefully.
func Serve(ctx context.Context, addr string, handler http.Handler, tlsConfig *tls.Config) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return serve(ctx, ln, handler, tlsConfig)
}

func serve(ctx context.Context, ln net.Listener, handler http.Handler, tlsConfig *tls.Config) error {
	// Requests' contexts end when shutdown starts, so live log streams stop instead of holding it up
	base, endRequests := context.WithCancel(context.WithoutCancel(ctx))
	defer endRequests()
	srv := &http.Server{
		Handler: handler,
		// No WriteTimeout: live log streams (SSE) keep responses open for a long time
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return base },
		TLSConfig:         tlsConfig,
		ErrorLog:          serverLog,
	}
	srv.RegisterOnShutdown(endRequests)
	// Plain HTTP on the same port gets only a redirect to HTTPS
	redirect := &http.Server{Handler: http.HandlerFunc(redirectToHTTPS), ReadHeaderTimeout: 10 * time.Second, ErrorLog: serverLog}

	tlsLn, plainLn := splitTLS(ln)
	errCh := make(chan error, 2)
	// The certificate comes from tlsConfig, so ServeTLS needs no files
	go func() { errCh <- srv.ServeTLS(tlsLn, "", "") }()
	go func() { errCh <- redirect.Serve(plainLn) }()
	slog.Info("api listening", "addr", ln.Addr().String())

	var stopped error
	select {
	case stopped = <-errCh:
		if errors.Is(stopped, http.ErrServerClosed) {
			stopped = nil
		}
	case <-ctx.Done():
	}

	// Let in-flight requests finish, but don't hang forever. One server stopping on its own stops the other too.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := errors.Join(stopped, srv.Shutdown(shutdownCtx), redirect.Shutdown(shutdownCtx)); err != nil {
		return err
	}
	slog.Info("api stopped")
	return nil
}
