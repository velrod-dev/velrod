package kube

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// Every object of an account's manifest carries its revision, which is how Velrod tells a cluster whose access an older
// Velrod gave, and the account itself is in kube-system
func TestAccountManifests(t *testing.T) {
	for _, c := range []struct {
		account Account
		kinds   []string
	}{
		{Observer, []string{"ServiceAccount", "ClusterRole", "ClusterRoleBinding"}},
		{Deployer, []string{"ServiceAccount", "ClusterRole", "ClusterRole", "ClusterRoleBinding", "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding"}},
	} {
		var kinds []string
		for doc := range strings.SplitSeq(c.account.Manifest, "\n---\n") {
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
			kinds = append(kinds, obj.Kind)
			if got := obj.Metadata.Annotations["velrod.dev/revision"]; got != c.account.Revision || len(got) != 12 {
				t.Errorf("%s: %s %s is at revision %q, want %q", c.account.Name, obj.Kind, obj.Metadata.Name, got, c.account.Revision)
			}
		}
		if !slices.Equal(kinds, c.kinds) {
			t.Errorf("%s: objects %v, want %v", c.account.Name, kinds, c.kinds)
		}
		if !strings.Contains(c.account.Manifest, "  name: "+c.account.Name+"\n  namespace: kube-system\n") {
			t.Errorf("the manifest names no account %s in kube-system", c.account.Name)
		}
	}
	if Observer.Revision == Deployer.Revision {
		t.Error("the accounts share a revision")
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
