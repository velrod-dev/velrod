package images

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// image is a random image for platform, whose config says what cfg does.
func image(t *testing.T, platform v1.Platform, cfg v1.Config) v1.Image {
	t.Helper()
	img, err := random.Image(1024, 2)
	if err != nil {
		t.Fatal(err)
	}
	file, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	file = file.DeepCopy()
	file.OS, file.Architecture, file.Variant, file.Config = platform.OS, platform.Architecture, platform.Variant, cfg
	if img, err = mutate.ConfigFile(img, file); err != nil {
		t.Fatal(err)
	}
	return img
}

// serve runs an in-memory registry behind gate, which may refuse a request first.
func serve(t *testing.T, gate func(w http.ResponseWriter, r *http.Request) bool) string {
	t.Helper()
	reg := registry.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gate == nil || gate(w, r) {
			reg.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func push(t *testing.T, ref string, write func(name.Reference) error) {
	t.Helper()
	parsed, err := name.ParseReference(ref, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := write(parsed); err != nil {
		t.Fatal(err)
	}
}

func TestRead(t *testing.T) {
	host := serve(t, nil)
	reader := Reader{insecure: true}
	amd := image(t, v1.Platform{OS: "linux", Architecture: "amd64"}, v1.Config{
		ExposedPorts: map[string]struct{}{"8080/tcp": {}, "53/udp": {}, "443": {}},
		User:         "1000:1000",
		Volumes:      map[string]struct{}{"/data": {}, "/cache": {}},
		Labels:       map[string]string{"org.opencontainers.image.title": "API", "org.opencontainers.image.source": "https://example.com/api"},
	})
	arm := image(t, v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}, v1.Config{ExposedPorts: map[string]struct{}{"9090/tcp": {}}})
	// An attestation sits beside the builds, as unknown/unknown
	attestation := image(t, v1.Platform{OS: "unknown", Architecture: "unknown"}, v1.Config{})
	index := mutate.AppendManifests(mutate.IndexMediaType(empty.Index, types.OCIImageIndex),
		mutate.IndexAddendum{Add: amd, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
		mutate.IndexAddendum{Add: arm, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}}},
		mutate.IndexAddendum{Add: attestation, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "unknown", Architecture: "unknown"}}})
	push(t, host+"/acme/api:1.29", func(ref name.Reference) error { return remote.WriteIndex(ref, index) })
	push(t, host+"/acme/single:1", func(ref name.Reference) error { return remote.Write(ref, arm) })

	got, err := reader.Read(t.Context(), host+"/acme/api:1.29", nil, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := index.Digest()
	if got.Repository != host+"/acme/api" || got.Tag != "1.29" || got.Digest != digest.String() ||
		got.Pinned() != host+"/acme/api:1.29@"+digest.String() {
		t.Errorf("read %+v", got)
	}
	if !slices.Equal(got.Platforms, []string{"linux/amd64", "linux/arm64/v8"}) || !got.Builds("amd64") || !got.Builds("arm64") || got.Builds("arm") {
		t.Errorf("platforms %v", got.Platforms)
	}
	// The amd64 build's config: its TCP ports, user and volumes
	if !slices.Equal(got.Ports, []int{443, 8080}) || got.User != "1000:1000" || got.Root() || !slices.Equal(got.Volumes, []string{"/cache", "/data"}) ||
		got.Title != "API" || got.Source != "https://example.com/api" || got.Size == 0 {
		t.Errorf("config %+v", got)
	}

	if got, err := reader.Read(t.Context(), host+"/acme/api:1.29", nil, "arm64"); err != nil || !slices.Equal(got.Ports, []int{9090}) || !got.Root() {
		t.Errorf("the arm64 build: %+v, %v", got, err)
	}
	// One build, of one platform, named by its digest
	armDigest, _ := arm.Digest()
	got, err = reader.Read(t.Context(), host+"/acme/single@"+armDigest.String(), nil, "amd64")
	if err != nil || got.Tag != "" || !slices.Equal(got.Platforms, []string{"linux/arm64/v8"}) || got.Pinned() != host+"/acme/single@"+armDigest.String() {
		t.Errorf("by digest: %+v, %v", got, err)
	}

	for ref, kind := range map[string]Kind{
		"Not An Image!!":           Invalid,
		host + "/acme/api:2.0":     NotFound,
		host + "/acme/missing:1.0": NotFound,
	} {
		_, err := reader.Read(t.Context(), ref, nil, "amd64")
		if imgErr, ok := errors.AsType[*Error](err); !ok || imgErr.Kind != kind {
			t.Errorf("%s: %v, want a %s error", ref, err, kind)
		}
	}
}

func TestReadWithALogin(t *testing.T) {
	host := serve(t, func(w http.ResponseWriter, r *http.Request) bool {
		if user, pass, ok := r.BasicAuth(); ok && user == "ada" && pass == "token" {
			return true
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
		http.Error(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`, http.StatusUnauthorized)
		return false
	})
	push(t, host+"/acme/private:1", func(ref name.Reference) error {
		return remote.Write(ref, image(t, v1.Platform{OS: "linux", Architecture: "amd64"}, v1.Config{}),
			remote.WithAuth(authn.FromConfig(authn.AuthConfig{Username: "ada", Password: "token"})))
	})
	reader := Reader{insecure: true}
	if _, err := reader.Read(t.Context(), host+"/acme/private:1", &Login{Username: "ada", Password: "token"}, "amd64"); err != nil {
		t.Fatal(err)
	}
	for login, want := range map[*Login]string{
		nil:                                    "it doesn't exist, or it's private, which takes a login",
		{Username: "ada", Password: "guessed"}: "refused the login",
	} {
		_, err := reader.Read(t.Context(), host+"/acme/private:1", login, "amd64")
		if imgErr, ok := errors.AsType[*Error](err); !ok || imgErr.Kind != Unauthorized || !strings.Contains(imgErr.Reason, want) {
			t.Errorf("login %v: %v, want an unauthorized error saying %q", login, err, want)
		}
	}
}

func TestReadRateLimited(t *testing.T) {
	host := serve(t, func(w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, `{"errors":[{"code":"TOOMANYREQUESTS","message":"rate limit"}]}`, http.StatusTooManyRequests)
		return false
	})
	_, err := Reader{insecure: true}.Read(t.Context(), host+"/acme/api:1", nil, "amd64")
	if imgErr, ok := errors.AsType[*Error](err); !ok || imgErr.Kind != RateLimited {
		t.Errorf("err = %v, want a rate-limited error", err)
	}
}

func TestRoot(t *testing.T) {
	for user, root := range map[string]bool{"": true, "root": true, "0": true, "0:0": true, "1000": false, "node": false, "nobody:nogroup": false} {
		if got := (Image{User: user}).Root(); got != root {
			t.Errorf("user %q: root %v, want %v", user, got, root)
		}
	}
}
