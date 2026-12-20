package kube

import (
	"os/exec"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestObserverManifest(t *testing.T) {
	docs := strings.Split(Observer.Manifest, "\n---\n")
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
		if got := obj.Metadata.Annotations["velrod.dev/revision"]; got != Observer.Revision || len(got) != 12 {
			t.Errorf("%s %s is at revision %q, want %q", obj.Kind, obj.Metadata.Name, got, Observer.Revision)
		}
	}
	if !strings.Contains(Observer.Manifest, "  name: "+Observer.Name+"\n  namespace: kube-system\n") {
		t.Errorf("the manifest names no account %s in kube-system", Observer.Name)
	}
}

// The observer's revision is what clusters set up or connected before it moved here carry: a different one would
// have every cluster apply it again for nothing
func TestObserverRevisionUnchanged(t *testing.T) {
	if Observer.Revision != "ef99252e0cb0" {
		t.Errorf("revision %s", Observer.Revision)
	}
}

func TestScriptsSyntax(t *testing.T) {
	for name, script := range map[string]string{"prelude.sh": Prelude + Observer.Ensure(), "access.sh": accessScript} {
		if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}
