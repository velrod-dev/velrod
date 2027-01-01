package garage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// As Garage 2.6.0 answers
const answer = `{
  "bytes": 1048576,
  "globalAliases": ["uploads"],
  "keys": [
    {"accessKeyId": "GK8f2b5f7d11fc7da9f18d0e50", "name": "default access key", "permissions": {"owner": true, "read": true, "write": true}},
    {"accessKeyId": "GKa0ba2c0b29cb747dbd96f77d", "name": "default access key", "permissions": {"owner": true, "read": true, "write": true}}
  ],
  "objects": 42,
  "quotas": {"maxObjects": null, "maxSize": null}
}`

func TestRead(t *testing.T) {
	var asked string
	b, err := Read(t.Context(), func(_ context.Context, command []string, input []byte) ([]byte, []byte, error) {
		asked = strings.Join(command, " ") + " < " + string(input)
		return []byte(answer), []byte("INFO garage_net::netapp: Connected\n"), nil
	}, "uploads")
	if err != nil || b.Objects != 42 || b.Bytes != 1<<20 || !slices.Equal(b.Keys, []Key{{"GK8f2b5f7d11fc7da9f18d0e50"}, {"GKa0ba2c0b29cb747dbd96f77d"}}) {
		t.Errorf("read %+v, %v", b, err)
	}
	if want := `/garage json-api GetBucketInfo - < {"globalAlias":"uploads"}`; asked != want {
		t.Errorf("asked %s, want %s", asked, want)
	}
}

func TestDeleteKey(t *testing.T) {
	var asked string
	run := func(says string, err error) Run {
		return func(_ context.Context, _ []string, input []byte) ([]byte, []byte, error) {
			asked = string(input)
			return []byte("null"), []byte(says), err
		}
	}
	if err := DeleteKey(t.Context(), run("", nil), "GK1"); err != nil || asked != `{"id":"GK1"}` {
		t.Errorf("asked %s, %v", asked, err)
	}
	err := DeleteKey(t.Context(), run("INFO Connected\nError: NoSuchAccessKey (404): Access key not found: GK1\n", errors.New("exit code 1")), "GK1")
	if err == nil || err.Error() != "garage's DeleteKey: NoSuchAccessKey (404): Access key not found: GK1" {
		t.Errorf("says %v", err)
	}
}
