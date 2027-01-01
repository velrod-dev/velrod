// Package templates is the catalog of what a project can have ready made: each template is one or more services with their
// images, variables and volumes, in a file of its own under catalog. It knows nothing of clusters.
package templates

import (
	"cmp"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"fmt"
	"maps"
	"path"
	"slices"

	"sigs.k8s.io/yaml"
)

// The categories of templates
const (
	Databases = "databases"
	Buckets   = "buckets"
)

// Template is a recipe for one or more services.
type Template struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Name     string `json:"name"`
	// Summary is what it's for, in a few words
	Summary string `json:"summary"`
	// Versions are those it comes in, the default first
	Versions []Version `json:"versions"`
	Services []Service `json:"services"`
}

// Version is a version of a template, by the release series whose data the next can't always read.
type Version struct {
	Series string `json:"series"`
	// Image is what a service of the template runs that names none of its own
	Image string `json:"image"`
}

// Service is one of a template's services.
type Service struct {
	// Key stands for its hostname in the variables of the template's other services
	Key string `json:"key"`
	// Name is what it's called, unless the project has one of that name
	Name  string `json:"name"`
	Image string `json:"image"`
	Ports []int  `json:"ports"`
	// CPU is in millicores, and Memory in MiB
	CPU    int    `json:"cpu"`
	Memory int    `json:"memory"`
	Start  string `json:"start"`
	// Volume is where it keeps its data, empty for one that keeps none
	Volume string `json:"volume"`
	// Secrets are the variables it gets a password of its own for
	Secrets []string `json:"secrets"`
	// Keys are the variables it gets a key of its own for, for an image that takes only ones of a form
	Keys      map[string]Key    `json:"keys"`
	Variables map[string]string `json:"variables"`
	Runtime   Runtime           `json:"runtime"`
	// Database is how to connect to it, nil for one that isn't a database, and Bucket for one that isn't a bucket
	Database *Database `json:"database"`
	Bucket   *Bucket   `json:"bucket"`
}

// Key is the form of a key: random bytes in hex, after the prefix.
type Key struct {
	Prefix string `json:"prefix"`
	Bytes  int    `json:"bytes"`
}

// Runtime is what only templates say of how a service runs, which its releases keep.
type Runtime struct {
	// Certificate is whether it gets a TLS certificate of its own, in CertificateFolder, which Group can read
	Certificate bool  `json:"certificate,omitempty"`
	Group       int64 `json:"group,omitempty"`
	// SharedMemory is how large its /dev/shm is, in MiB, 0 for the container runtime's usual
	SharedMemory int `json:"sharedMemory,omitempty"`
	// Folder is the folder of its volume that it mounts, as a new disk may have files of its own
	Folder string `json:"folder,omitempty"`
	// AVX is whether it runs only on CPUs with AVX, where they're x86
	AVX bool `json:"avx,omitempty"`
	// User is the user it runs as, for an image that would run as root, 0 for the image's own
	User int64 `json:"user,omitempty"`
	// ReadOnly is whether it writes to its volume alone
	ReadOnly bool `json:"readOnly,omitempty"`
	// Environment is the variables its container gets, each from the one of the service's it names, which are all it gets.
	// Without any, it gets the service's as they are
	Environment map[string]string `json:"environment,omitempty"`
	// Files are what it finds beside what its image has, by path
	Files map[string]string `json:"files,omitempty"`
}

// CertificateFolder is where a service with a certificate has it: ca.crt, tls.crt and tls.key, and the last two in tls.pem.
const CertificateFolder = "/etc/velrod/tls"

// Database is how to connect to a database, by the names of its variables.
type Database struct {
	// URL is the variable apps connect by
	URL      string `json:"url"`
	User     string `json:"user"`
	Password string `json:"password"`
	// Name is empty for one that has no databases by name
	Name string `json:"name"`
	// Fixed are the variables it reads only as it first starts, so changing them later would change nothing in it
	Fixed []string `json:"fixed"`
	// Outside is how to connect from outside the project, over TLS
	Outside Outside `json:"outside"`
}

// Outside is the port a database takes TLS at, the only one that can open to nodes, and its URL there, in which
// ${{ADDRESS}} is the address with its port.
type Outside struct {
	Port int    `json:"port"`
	URL  string `json:"url"`
}

// Bucket is how to connect to a bucket over the S3 API, by the names of its variables.
type Bucket struct {
	Name     string `json:"name"`
	Endpoint string `json:"endpoint"`
	Region   string `json:"region"`
	KeyID    string `json:"keyID"`
	Secret   string `json:"secret"`
}

//go:embed catalog
var files embed.FS

// catalog is every template, by category, and within it as people look for them.
var catalog = func() []Template {
	entries, err := files.ReadDir("catalog")
	if err != nil {
		panic(err)
	}
	out := make([]Template, len(entries))
	for i, e := range entries {
		data, err := files.ReadFile(path.Join("catalog", e.Name()))
		if err == nil {
			err = yaml.UnmarshalStrict(data, &out[i])
		}
		if err != nil {
			panic(fmt.Errorf("template %s: %w", e.Name(), err))
		}
	}
	slices.SortFunc(out, func(a, b Template) int {
		return cmp.Or(cmp.Compare(a.Category, b.Category), cmp.Compare(rank(a.ID), rank(b.ID)), cmp.Compare(a.Name, b.Name))
	})
	return out
}()

// The most used first
var order = []string{"postgres", "mysql", "mariadb", "redis", "valkey", "mongodb"}

func rank(id string) int {
	if i := slices.Index(order, id); i >= 0 {
		return i
	}
	return len(order)
}

// List is the templates of the category, or all of them for an empty one.
func List(category string) []Template {
	return slices.DeleteFunc(slices.Clone(catalog), func(t Template) bool { return category != "" && t.Category != category })
}

// Get is the template with the ID, if there is one.
func Get(id string) (Template, bool) {
	i := slices.IndexFunc(catalog, func(t Template) bool { return t.ID == id })
	if i < 0 {
		return Template{}, false
	}
	return catalog[i], true
}

// Version is the version of the series, or the default one for an empty series, if it has it.
func (t Template) Version(series string) (Version, bool) {
	if series == "" {
		return t.Versions[0], true
	}
	i := slices.IndexFunc(t.Versions, func(v Version) bool { return v.Series == series })
	if i < 0 {
		return Version{}, false
	}
	return t.Versions[i], true
}

// ServiceOf is the template's service with the key, empty when the catalog has it no more.
func ServiceOf(template, key string) Service {
	t, _ := Get(template)
	for _, s := range t.Services {
		if s.Key == key {
			return s
		}
	}
	return Service{}
}

// NewVariables are the variables a new one of the service starts with, its passwords and keys made for it.
func (s Service) NewVariables() map[string]string {
	vars := maps.Clone(s.Variables)
	if vars == nil {
		vars = map[string]string{}
	}
	for _, key := range s.Secrets {
		vars[key] = password()
	}
	maps.Copy(vars, s.NewKeys())
	return vars
}

// NewKeys are new keys for the variables that have one.
func (s Service) NewKeys() map[string]string {
	keys := make(map[string]string, len(s.Keys))
	for name, k := range s.Keys {
		b := make([]byte, k.Bytes)
		// Never fails
		_, _ = rand.Read(b)
		keys[name] = k.Prefix + hex.EncodeToString(b)
	}
	return keys
}

const passwordLength = 32

// password is letters and digits alone, so a URL takes it as it is.
func password() string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, 0, passwordLength)
	var b [1]byte
	for len(out) < passwordLength {
		// crypto/rand never fails. What's past the last whole run of letters is left out, so each is as likely
		_, _ = rand.Read(b[:])
		if int(b[0]) < 256/len(letters)*len(letters) {
			out = append(out, letters[int(b[0])%len(letters)])
		}
	}
	return string(out)
}
