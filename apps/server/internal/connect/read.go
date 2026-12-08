// Package connect takes in clusters Velrod didn't create. It reads one from its kubeadm control plane, over SSH, and
// says why Velrod can't take it in, when it can't.
package connect

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

//go:embed read.sh
var readScript string

// runner runs a command on a server over SSH, as a *remote.Client does.
type runner interface {
	Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error)
}

// Read reads the cluster whose control plane r is logged in to, running read.sh as root, through sudo unless the
// login is root's. It returns an error only when it couldn't read the cluster, as when the API server doesn't answer;
// what keeps Velrod from taking the cluster in is in the Found's Problems.
func Read(ctx context.Context, r runner, root bool) (Found, error) {
	cmd := "bash -s"
	if !root {
		cmd = "sudo -n " + cmd
	}
	out, err := r.Run(ctx, cmd, strings.NewReader(readScript))
	if err != nil {
		return Found{}, err
	}
	if out.ExitCode != 0 {
		return Found{}, fmt.Errorf("couldn't run commands as root: %s", lastLine(string(out.Stderr)))
	}
	c, err := parse(string(out.Stdout))
	if errors.Is(err, errNotKubeadm) {
		return Found{Problems: []string{"The server has no /etc/kubernetes/admin.conf, so it isn't the control plane of a cluster kubeadm made: Velrod reads a cluster through one."}}, nil
	}
	if err != nil {
		return Found{}, err
	}
	return c.found(), nil
}

// errNotKubeadm means the server has no admin.conf, which kubeadm writes on a control plane
var errNotKubeadm = errors.New("no /etc/kubernetes/admin.conf")

// section is one of read.sh's reads: how its command exited, and what it printed.
type section struct {
	status int
	out    string
}

// sections splits read.sh's output into its reads, by name.
func sections(out string) map[string]section {
	all := map[string]section{}
	var name string
	var cur section
	var body []string
	flush := func() {
		if name != "" {
			cur.out = strings.Join(body, "\n")
			all[name] = cur
		}
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		if header, ok := strings.CutPrefix(line, "=== "); ok {
			if n, status, ok := strings.Cut(header, " "); ok {
				if code, err := strconv.Atoi(status); err == nil {
					flush()
					name, cur, body = n, section{status: code}, nil
					continue
				}
			}
		}
		body = append(body, line)
	}
	flush()
	return all
}

// parse reads what read.sh printed into the cluster it describes.
func parse(out string) (cluster, error) {
	s := sections(out)
	if s["admin.conf"].status != 0 {
		return cluster{}, errNotKubeadm
	}
	// The other reads need the API server, which this one finds answering
	if v := s["version"]; v.status != 0 {
		return cluster{}, fmt.Errorf("kubectl couldn't read the cluster: %s", lastLine(v.out))
	}
	c := cluster{machineID: strings.TrimSpace(s["machine-id"].out), apt: s["apt"].status == 0}
	var version struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := json.Unmarshal([]byte(s["version"].out), &version); err != nil {
		return cluster{}, fmt.Errorf("the API server's version didn't read as JSON: %w", err)
	}
	c.release = version.GitVersion

	switch cfg := s["kubeadm-config"]; {
	case cfg.status == 0:
		c.config = &clusterConfiguration{}
		if err := yaml.Unmarshal([]byte(cfg.out), c.config); err != nil {
			return cluster{}, fmt.Errorf("kubeadm's ClusterConfiguration didn't read as YAML: %w", err)
		}
	case !strings.Contains(cfg.out, "NotFound"):
		return cluster{}, fmt.Errorf("kubectl couldn't read kubeadm's config: %s", lastLine(cfg.out))
	}

	n := s["nodes"]
	if n.status != 0 {
		return cluster{}, fmt.Errorf("kubectl couldn't read the cluster's Nodes: %s", lastLine(n.out))
	}
	var list struct {
		Items []kubeNode `json:"items"`
	}
	if err := json.Unmarshal([]byte(n.out), &list); err != nil {
		return cluster{}, fmt.Errorf("the cluster's Nodes didn't read as JSON: %w", err)
	}
	c.nodes = list.Items

	ds := s["daemonsets"]
	if ds.status != 0 {
		return cluster{}, fmt.Errorf("kubectl couldn't read the cluster's DaemonSets: %s", lastLine(ds.out))
	}
	c.daemonSets = strings.Fields(ds.out)

	cc := s["cilium-config"]
	if cc.status != 0 {
		return cluster{}, fmt.Errorf("kubectl couldn't read Cilium's config: %s", lastLine(cc.out))
	}
	if strings.TrimSpace(cc.out) != "" {
		var cm struct {
			Data map[string]string `json:"data"`
		}
		if err := json.Unmarshal([]byte(cc.out), &cm); err != nil {
			return cluster{}, fmt.Errorf("Cilium's config didn't read as JSON: %w", err)
		}
		c.cilium = cm.Data
	}
	return c, nil
}

// lastLine is the last line of out that isn't blank, where kubectl and sudo say what went wrong.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
