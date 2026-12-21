package images

import (
	"context"
	"crypto/sha256"
	"strings"
	"sync"
	"time"
)

// cacheFor is how long a read stays fresh: long enough that a form reading the image as it's typed doesn't spend a
// registry's pull allowance twice, short enough that a tag pushed again shows its new digest soon.
const cacheFor = time.Minute

// maxCached bounds the reads kept, dropping the oldest past it.
const maxCached = 256

// Cache reads images through a Reader, keeping each one it read for a minute, by reference, login and architecture.
// It keeps only images it read, never why it couldn't, so a login fixed works at once.
type Cache struct {
	reader interface {
		Read(ctx context.Context, ref string, login *Login, arch string) (Image, error)
	}
	now func() time.Time

	mu    sync.Mutex
	reads map[[sha256.Size]byte]cached
}

type cached struct {
	image Image
	at    time.Time
}

// NewCache reads images with r, keeping what it read for a minute.
func NewCache(r Reader) *Cache {
	return &Cache{reader: r, now: time.Now, reads: map[[sha256.Size]byte]cached{}}
}

// Read reads the image as Reader.Read does, or returns what it read of it within the last minute.
func (c *Cache) Read(ctx context.Context, ref string, login *Login, arch string) (Image, error) {
	key := cacheKey(ref, login, arch)
	now := c.now()
	c.mu.Lock()
	hit, ok := c.reads[key]
	c.mu.Unlock()
	if ok && now.Sub(hit.at) < cacheFor {
		return hit.image, nil
	}
	img, err := c.reader.Read(ctx, ref, login, arch)
	if err != nil {
		return Image{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.reads {
		if now.Sub(v.at) >= cacheFor {
			delete(c.reads, k)
		}
	}
	if len(c.reads) >= maxCached {
		var oldest [sha256.Size]byte
		first := true
		for k, v := range c.reads {
			if first || v.at.Before(c.reads[oldest].at) {
				oldest, first = k, false
			}
		}
		delete(c.reads, oldest)
	}
	c.reads[key] = cached{image: img, at: now}
	return img, nil
}

// cacheKey hashes the login in, so the cache holds no password and one login's read never serves another.
func cacheKey(ref string, login *Login, arch string) [sha256.Size]byte {
	parts := []string{strings.TrimSpace(ref), arch}
	if login != nil {
		parts = append(parts, login.Username, login.Password)
	}
	return sha256.Sum256([]byte(strings.Join(parts, "\x00")))
}
