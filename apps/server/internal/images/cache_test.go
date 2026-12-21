package images

import (
	"context"
	"errors"
	"testing"
	"time"
)

type countingReader struct {
	reads int
	err   error
}

func (c *countingReader) Read(_ context.Context, ref string, _ *Login, arch string) (Image, error) {
	c.reads++
	return Image{Repository: ref, Platforms: []string{"linux/" + arch}}, c.err
}

func TestCache(t *testing.T) {
	r := &countingReader{}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	c := &Cache{reader: r, now: func() time.Time { return now }, reads: map[[32]byte]cached{}}
	read := func(ref string, login *Login, arch string) {
		t.Helper()
		if _, err := c.Read(t.Context(), ref, login, arch); err != nil && r.err == nil {
			t.Fatal(err)
		}
	}

	read("nginx:1.29", nil, "amd64")
	read(" nginx:1.29 ", nil, "amd64")
	if r.reads != 1 {
		t.Errorf("the same image twice in a minute: %d reads", r.reads)
	}
	// Another architecture or login is another read, and so is one a minute later
	read("nginx:1.29", nil, "arm64")
	read("nginx:1.29", &Login{Username: "ada", Password: "a"}, "amd64")
	read("nginx:1.29", &Login{Username: "ada", Password: "b"}, "amd64")
	if r.reads != 4 {
		t.Errorf("other architectures and logins: %d reads, want 4", r.reads)
	}
	now = now.Add(cacheFor)
	read("nginx:1.29", nil, "amd64")
	if r.reads != 5 {
		t.Errorf("a minute later: %d reads, want 5", r.reads)
	}

	// Why a read failed is never kept, so fixing it works at once
	r.err = &Error{Kind: Unauthorized, Reason: "The registry refused the login."}
	if _, err := c.Read(t.Context(), "ghcr.io/acme/api:2", nil, "amd64"); !errors.Is(err, r.err) {
		t.Errorf("got %v", err)
	}
	r.err = nil
	read("ghcr.io/acme/api:2", nil, "amd64")
	if r.reads != 7 {
		t.Errorf("after a failure: %d reads, want 7", r.reads)
	}
}

func TestCacheIsBounded(t *testing.T) {
	r := &countingReader{}
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	c := &Cache{reader: r, now: func() time.Time { return now }, reads: map[[32]byte]cached{}}
	for i := range maxCached + 10 {
		now = now.Add(time.Millisecond)
		if _, err := c.Read(t.Context(), "nginx:"+time.Duration(i).String(), nil, "amd64"); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.reads) != maxCached {
		t.Errorf("holds %d reads, want %d", len(c.reads), maxCached)
	}
}
