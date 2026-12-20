package metrics

import (
	"context"
	"net/http"

	"github.com/velrod-dev/velrod/apps/server/internal/kube"
)

// kubeAPI is the cluster's API server, as Velrod's read-only account reaches it through a control plane's login.
type kubeAPI struct {
	*kube.Access
	client *http.Client
}

// nodes lists the cluster's Nodes.
func (api kubeAPI) nodes(ctx context.Context) ([]kubeNode, error) {
	var list struct {
		Items []kubeNode `json:"items"`
	}
	err := getJSON(ctx, api.client, api.Server.JoinPath("/api/v1/nodes").String(), api.Token, &list)
	return list.Items, err
}
