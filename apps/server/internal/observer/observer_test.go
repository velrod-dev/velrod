package observer

import (
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestManifest(t *testing.T) {
	docs := strings.Split(Manifest, "\n---\n")
	if len(docs) != 3 {
		t.Fatalf("got %d objects, want the account, its ClusterRole and their binding", len(docs))
	}
	for _, doc := range docs {
		var obj struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatal(err)
		}
		if got := obj.Metadata.Annotations["velrod.dev/revision"]; got != Revision || len(got) != 12 {
			t.Errorf("%s %s is at revision %q, want %q", obj.Kind, obj.Metadata.Name, got, Revision)
		}
	}
	if !strings.Contains(Manifest, "  name: "+Name+"\n  namespace: kube-system\n") {
		t.Errorf("the manifest names no account %s in kube-system", Name)
	}
}
