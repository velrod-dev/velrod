// Package garage asks a bucket's Garage server about it, and has it let go of keys, with the garage command in its container.
package garage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Run runs a command in the server's container with the input, as kubectl exec does, and returns what it wrote to its output
// and its errors.
type Run func(ctx context.Context, command []string, input []byte) (out, errs []byte, err error)

// Bucket is what the server says of a bucket.
type Bucket struct {
	Objects, Bytes int64
	// Keys are the IDs of those it can be used with
	Keys []string
}

// Read returns what the server says of the bucket of the name.
func Read(ctx context.Context, run Run, name string) (Bucket, error) {
	var says struct {
		Objects int64 `json:"objects"`
		Bytes   int64 `json:"bytes"`
		Keys    []struct {
			ID string `json:"accessKeyId"`
		} `json:"keys"`
	}
	if err := call(ctx, run, "GetBucketInfo", map[string]string{"globalAlias": name}, &says); err != nil {
		return Bucket{}, err
	}
	b := Bucket{Objects: says.Objects, Bytes: says.Bytes, Keys: make([]string, len(says.Keys))}
	for i, k := range says.Keys {
		b.Keys[i] = k.ID
	}
	return b, nil
}

// DeleteKey has the server take the key no more, for good: it never starts with a key it once deleted.
func DeleteKey(ctx context.Context, run Run, id string) error {
	return call(ctx, run, "DeleteKey", map[string]string{"id": id}, nil)
}

// call asks for the endpoint of Garage's admin API, which its command reaches without a port open for it.
func call(ctx context.Context, run Run, endpoint string, payload, answer any) error {
	input, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	out, errs, err := run(ctx, []string{"/garage", "json-api", endpoint, "-"}, input)
	if err != nil {
		// It logs before the line that says why
		for line := range strings.Lines(string(errs)) {
			if why, ok := strings.CutPrefix(strings.TrimSpace(line), "Error: "); ok {
				err = errors.New(why)
			}
		}
		return fmt.Errorf("garage's %s: %w", endpoint, err)
	}
	if answer == nil {
		return nil
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), answer); err != nil {
		return fmt.Errorf("garage's %s answered with something else: %w", endpoint, err)
	}
	return nil
}
