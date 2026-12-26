package volumes

import (
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	corev1ac "k8s.io/client-go/applyconfigurations/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/velrod-dev/velrod/apps/server/internal/remote"
)

// folderSize is the size a folder's claim asks for, and its PersistentVolume says it has. Kubernetes wants one, and holds
// nothing to it: a folder has its node's disk.
var folderSize = resource.MustParse("1Gi")

// labels are what the volume's objects carry.
func (v Volume) labels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/managed-by": "velrod",
		"velrod.dev/project":           v.ProjectID.String(),
		"velrod.dev/environment":       v.EnvironmentID.String(),
		"velrod.dev/volume":            v.ID.String(),
	}
}

// claimCall is the call of claims.sh's claim that makes the volume's claim, and what it's bound to, on the node whose
// hostname label is label when it's a folder there.
func (v Volume) claimCall(label string) (string, error) {
	claim := corev1ac.PersistentVolumeClaimSpec().WithAccessModes(corev1.ReadWriteOnce).WithStorageClassName(v.Class)
	asks := func(size resource.Quantity) *corev1ac.VolumeResourceRequirementsApplyConfiguration {
		return corev1ac.VolumeResourceRequirements().WithRequests(corev1.ResourceList{corev1.ResourceStorage: size})
	}
	var bound any
	name, keep := "", ""
	switch {
	case v.Class == "":
		name = persistentVolume(v.ID)
		claim.WithVolumeName(name).WithResources(asks(folderSize))
		bound = corev1ac.PersistentVolume(name).WithLabels(v.labels()).WithSpec(corev1ac.PersistentVolumeSpec().
			WithCapacity(corev1.ResourceList{corev1.ResourceStorage: folderSize}).
			WithAccessModes(corev1.ReadWriteOnce).
			// Whatever deletes the claim, its data stays
			WithPersistentVolumeReclaimPolicy(corev1.PersistentVolumeReclaimRetain).
			WithStorageClassName("").
			WithClaimRef(corev1ac.ObjectReference().WithAPIVersion("v1").WithKind("PersistentVolumeClaim").WithNamespace(v.Namespace).WithName(v.Claim)).
			WithLocal(corev1ac.LocalVolumeSource().WithPath(Folder(v.ID))).
			WithNodeAffinity(corev1ac.VolumeNodeAffinity().WithRequired(corev1ac.NodeSelector().WithNodeSelectorTerms(
				corev1ac.NodeSelectorTerm().WithMatchExpressions(corev1ac.NodeSelectorRequirement().
					WithKey(corev1.LabelHostname).WithOperator(corev1.NodeSelectorOpIn).WithValues(label))))))
	default:
		claim.WithResources(asks(resource.MustParse(fmt.Sprintf("%dGi", v.SizeGiB))))
		if v.disk != nil {
			var disk struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(v.disk, &disk); err != nil {
				return "", fmt.Errorf("read what %s's disk came as: %w", v.Name, err)
			}
			name, keep, bound = disk.Metadata.Name, "keep", v.disk
			claim.WithVolumeName(name)
		}
	}
	doc, err := yaml.Marshal(corev1ac.PersistentVolumeClaim(v.Claim, v.Namespace).WithLabels(v.labels()).WithSpec(claim))
	if err != nil {
		return "", err
	}
	manifests := string(doc)
	if bound != nil {
		if doc, err = yaml.Marshal(bound); err != nil {
			return "", err
		}
		manifests += "=== volume\n" + string(doc)
	}
	return fmt.Sprintf("claim %s %s %s <<'VELROD'\n%sVELROD\n", remote.Quote(v.Claim), remote.Quote(name), remote.Quote(keep), manifests), nil
}
