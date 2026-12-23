package setup

import (
	"context"
	"fmt"
	"strings"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

// Helm's releases come from get.helm.sh with SHA-256 sums (helm.sh/docs/intro/install, checked 2026-12-06)
const helmRepo = "helm/helm"

// helm is Helm on a node, for as long as a stage renders charts with it.
type helm struct {
	n *stageChanges
	// dir holds it, with its cache and config, and what it renders; bin is its binary there
	dir, bin string
}

// helm downloads Helm's latest release to the node, in a directory named for the run. done removes the directory, and
// is there to call even when it couldn't.
func (s *stageChanges) helm(ctx context.Context) (h helm, done func(), err error) {
	done = func() {}
	version, err := s.latestRelease(ctx, helmRepo)
	if err != nil {
		return h, done, err
	}
	arch, err := s.arch(ctx)
	if err != nil {
		return h, done, err
	}
	dir := "/var/tmp/" + strings.TrimPrefix(s.suffix, ".")
	if err := s.change(ctx, "install -d -m 0700 "+remote.Quote(dir), ""); err != nil {
		return h, done, err
	}
	done = func() { _ = s.change(context.WithoutCancel(ctx), "rm -rf "+remote.Quote(dir), "") }
	s.log(runlog.Info, fmt.Sprintf("Downloading Helm %s, its latest release, to render charts with.", version))
	name := fmt.Sprintf("helm-v%s-linux-%s.tar.gz", version, arch)
	archive, err := s.download(ctx, dir, "https://get.helm.sh/"+name)
	if err != nil {
		return h, done, err
	}
	if _, err := s.download(ctx, dir, "https://get.helm.sh/"+name+".sha256sum"); err != nil {
		return h, done, err
	}
	if err := s.change(ctx, "cd "+remote.Quote(dir)+" && sha256sum -c --strict "+remote.Quote(name+".sha256sum"), ""); err != nil {
		return h, done, err
	}
	if err := s.change(ctx, "tar -xzf "+remote.Quote(archive)+" -C "+remote.Quote(dir)+" linux-"+arch+"/helm", ""); err != nil {
		return h, done, err
	}
	return helm{n: s, dir: dir, bin: dir + "/linux-" + arch + "/helm"}, done, nil
}

// command is Helm with args, everything it keeps in its directory and what it says in a log there.
func (h helm) command(args string) string {
	return fmt.Sprintf("HELM_CACHE_HOME=%[1]s/cache HELM_CONFIG_HOME=%[1]s/config HELM_DATA_HOME=%[1]s/data %[2]s %[3]s 2>%[4]s",
		h.dir, h.bin, args, remote.Quote(h.dir+"/helm.log"))
}

// why is the last thing Helm said, as when it failed.
func (h helm) why(ctx context.Context) string {
	out, _, _ := h.n.read(ctx, "tail -n 1 "+remote.Quote(h.dir+"/helm.log"))
	return strings.TrimSpace(out)
}
