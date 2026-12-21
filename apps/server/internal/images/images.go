// Package images reads container images from their registries: what a tag names, pinned to its digest, the platforms
// it's built for, and what its config says of how it runs, as its ports, its user and its volumes.
package images

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// readTimeout bounds reading an image: its index, one platform's manifest and its config
const readTimeout = 20 * time.Second

// Login is an account on a registry, which Velrod reads a private image with, and the cluster pulls it with.
type Login struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Image is what Velrod read of an image.
type Image struct {
	// Repository is the image's name in full, such as docker.io/library/nginx, and Tag the tag it was read at, empty
	// for one named by its digest
	Repository string
	Tag        string
	// Digest is of what the tag names: the index of a multi-platform image, or its one manifest
	Digest string
	// Platforms are those it's built for, as os/architecture with any variant, such as linux/arm64/v8
	Platforms []string
	// The rest is of the one platform Velrod read: its config's exposed TCP ports, user and volumes, its layers' size
	// compressed, and its OCI labels' title and source
	Ports   []int
	User    string
	Volumes []string
	Size    int64
	Title   string
	Source  string
}

// Pinned is the reference Kubernetes pulls it by: the tag with the digest, which wins.
func (i Image) Pinned() string {
	if i.Tag == "" {
		return i.Repository + "@" + i.Digest
	}
	return i.Repository + ":" + i.Tag + "@" + i.Digest
}

// Root reports whether the image runs as root: its config names no user, root, or user ID 0.
func (i Image) Root() bool {
	user, _, _ := strings.Cut(i.User, ":")
	return user == "" || user == "root" || user == "0"
}

// Builds reports whether the image has a build for Linux on the architecture, as a node's Kubernetes names it.
func (i Image) Builds(arch string) bool {
	return slices.ContainsFunc(i.Platforms, func(p string) bool { return strings.HasPrefix(p+"/", "linux/"+arch+"/") })
}

// Kind is what kept Velrod from reading an image.
type Kind string

const (
	Invalid      Kind = "invalid"
	NotFound     Kind = "not-found"
	Unauthorized Kind = "unauthorized"
	RateLimited  Kind = "rate-limited"
	Unreachable  Kind = "unreachable"
)

// Error says why Velrod couldn't read an image, in a sentence for the person to act on.
type Error struct {
	Kind   Kind
	Reason string
}

func (e *Error) Error() string { return e.Reason }

// Reader reads images from their registries. The zero Reader reads them over HTTPS.
type Reader struct {
	// For tests: registries over plain HTTP, and the transport that reaches them
	insecure  bool
	transport http.RoundTripper
}

// Read reads the image ref names, as typed, such as nginx:1.29 or ghcr.io/acme/api@sha256:…, logged in as login when
// it's given. Of a multi-platform image it reads the Linux build for arch, or else for amd64, or else the first. It
// returns an *Error when the reference, the registry or the login is why it couldn't.
func (r Reader) Read(ctx context.Context, ref string, login *Login, arch string) (Image, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var opts []name.Option
	if r.insecure {
		opts = append(opts, name.Insecure)
	}
	parsed, err := name.ParseReference(strings.TrimSpace(ref), opts...)
	if err != nil {
		return Image{}, &Error{Invalid, fmt.Sprintf("%q isn't an image reference, such as nginx:1.29 or ghcr.io/acme/api:2.1.", ref)}
	}
	remoteOpts := []remote.Option{remote.WithContext(ctx), remote.WithUserAgent("velrod")}
	if login != nil {
		remoteOpts = append(remoteOpts, remote.WithAuth(authn.FromConfig(authn.AuthConfig{Username: login.Username, Password: login.Password})))
	}
	if r.transport != nil {
		remoteOpts = append(remoteOpts, remote.WithTransport(r.transport))
	}
	img, err := read(parsed, arch, remoteOpts)
	if err != nil {
		return Image{}, explain(err, parsed, login != nil)
	}
	return img, nil
}

func read(ref name.Reference, arch string, opts []remote.Option) (Image, error) {
	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return Image{}, err
	}
	out := Image{Repository: repository(ref), Digest: desc.Digest.String()}
	if tag, ok := ref.(name.Tag); ok {
		out.Tag = tag.TagStr()
	}
	var image v1.Image
	if desc.MediaType.IsIndex() {
		index, err := desc.ImageIndex()
		if err != nil {
			return Image{}, err
		}
		manifest, err := index.IndexManifest()
		if err != nil {
			return Image{}, err
		}
		var builds []v1.Descriptor
		for _, m := range manifest.Manifests {
			// Attestations sit beside the builds, as unknown/unknown
			if m.Platform != nil && m.Platform.OS != "unknown" {
				builds = append(builds, m)
				out.Platforms = append(out.Platforms, platform(m.Platform))
			}
		}
		if len(builds) == 0 {
			return Image{}, errors.New("its index lists no builds")
		}
		chosen := builds[0]
		for _, want := range []string{arch, "amd64"} {
			if i := slices.IndexFunc(builds, func(m v1.Descriptor) bool { return m.Platform.OS == "linux" && m.Platform.Architecture == want }); i >= 0 {
				chosen = builds[i]
				break
			}
		}
		if image, err = index.Image(chosen.Digest); err != nil {
			return Image{}, err
		}
	} else if image, err = desc.Image(); err != nil {
		return Image{}, err
	}
	config, err := image.ConfigFile()
	if err != nil {
		return Image{}, err
	}
	if !desc.MediaType.IsIndex() {
		out.Platforms = []string{platform(config.Platform())}
	}
	for port := range config.Config.ExposedPorts {
		number, protocol, _ := strings.Cut(port, "/")
		if n, err := strconv.Atoi(number); err == nil && cmp.Or(protocol, "tcp") == "tcp" {
			out.Ports = append(out.Ports, n)
		}
	}
	slices.Sort(out.Ports)
	for v := range config.Config.Volumes {
		out.Volumes = append(out.Volumes, v)
	}
	slices.Sort(out.Volumes)
	out.User = config.Config.User
	out.Title, out.Source = config.Config.Labels["org.opencontainers.image.title"], config.Config.Labels["org.opencontainers.image.source"]
	if manifest, err := image.Manifest(); err == nil {
		for _, l := range manifest.Layers {
			out.Size += l.Size
		}
	}
	return out, nil
}

// repository is the image's name in full, as people write it: Docker Hub's as docker.io/library/nginx, rather than
// index.docker.io, the host go-containerregistry names, which containerd pulls from the same.
func repository(ref name.Reference) string {
	repo := ref.Context()
	if repo.RegistryStr() == name.DefaultRegistry {
		return "docker.io/" + repo.RepositoryStr()
	}
	return repo.Name()
}

// platform is p as os/architecture, with its variant when it has one.
func platform(p *v1.Platform) string {
	if p == nil {
		return "unknown"
	}
	s := p.OS + "/" + p.Architecture
	if p.Variant != "" {
		s += "/" + p.Variant
	}
	return s
}

// explain turns what the registry answered into an *Error, or leaves an error that isn't the registry's.
func explain(err error, ref name.Reference, loggedIn bool) error {
	registry, image := ref.Context().RegistryStr(), repository(ref)
	if registry == name.DefaultRegistry {
		registry = "Docker Hub"
	}
	if terr, ok := errors.AsType[*transport.Error](err); ok {
		codes := make([]transport.ErrorCode, len(terr.Errors))
		for i, d := range terr.Errors {
			codes[i] = d.Code
		}
		has := func(c transport.ErrorCode) bool { return slices.Contains(codes, c) }
		switch {
		case terr.StatusCode == http.StatusTooManyRequests || has(transport.TooManyRequestsErrorCode):
			return &Error{RateLimited, fmt.Sprintf("%s limits how often an address reads images without a login. Add a login to read %s, or try again later.", registry, image)}
		case (terr.StatusCode == http.StatusUnauthorized || terr.StatusCode == http.StatusForbidden || has(transport.UnauthorizedErrorCode) ||
			has(transport.DeniedErrorCode)) && loggedIn:
			return &Error{Unauthorized, fmt.Sprintf("%s refused the login for %s. Check the username and token, and that the token may read it.", registry, image)}
		case terr.StatusCode == http.StatusUnauthorized || terr.StatusCode == http.StatusForbidden || has(transport.UnauthorizedErrorCode) ||
			has(transport.DeniedErrorCode):
			return &Error{Unauthorized, fmt.Sprintf("%s didn't let Velrod read %s: it doesn't exist, or it's private, which takes a login.", registry, image)}
		case terr.StatusCode == http.StatusNotFound || has(transport.ManifestUnknownErrorCode) || has(transport.NameUnknownErrorCode):
			if tag, ok := ref.(name.Tag); ok {
				return &Error{NotFound, fmt.Sprintf("%s has no image %s:%s. Check the name and the tag.", registry, image, tag.TagStr())}
			}
			return &Error{NotFound, fmt.Sprintf("%s has no image %s@%s.", registry, image, ref.Identifier())}
		}
		return &Error{Unreachable, fmt.Sprintf("%s answered %d %s when Velrod read %s.", registry, terr.StatusCode, http.StatusText(terr.StatusCode), image)}
	}
	if netErr, ok := errors.AsType[net.Error](err); ok || errors.Is(err, context.DeadlineExceeded) {
		if ok && netErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			return &Error{Unreachable, fmt.Sprintf("%s didn't answer in time. Check that Velrod's server can reach it.", registry)}
		}
		return &Error{Unreachable, fmt.Sprintf("Velrod couldn't reach %s: %v.", registry, err)}
	}
	return fmt.Errorf("read %s: %w", ref, err)
}

// RegistryOf is the registry a reference's image is on, as a .dockerconfigjson names it: Docker Hub as
// https://index.docker.io/v1/, as Docker writes it, and any other by its host.
func RegistryOf(ref string) string {
	parsed, err := name.ParseReference(ref)
	if err != nil {
		return ""
	}
	if registry := parsed.Context().RegistryStr(); registry != name.DefaultRegistry {
		return registry
	}
	return "https://index.docker.io/v1/"
}
