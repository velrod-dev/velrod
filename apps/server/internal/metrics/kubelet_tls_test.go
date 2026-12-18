package metrics

import (
	"reflect"
	"testing"
)

func TestKubeletCertFile(t *testing.T) {
	const kubeadm = "/var/lib/kubelet/config.yaml"
	for _, tt := range []struct {
		name, args, configPath, config string
		want                           []string
	}{
		{"kubeadm's", "/usr/bin/kubelet\n--config=" + kubeadm, kubeadm, "kind: KubeletConfiguration\n", nil},
		{"in the config", "/usr/bin/kubelet", kubeadm, "kind: KubeletConfiguration\ntlsCertFile: /etc/kubelet-tls/kubelet.crt\n",
			[]string{"/etc/kubelet-tls/kubelet.crt"}},
		// YAML's comments and quotes are no part of the path
		{"with a comment", "", kubeadm, "tlsCertFile: \"/etc/kubelet tls/kubelet.crt\" # our own\n", []string{"/etc/kubelet tls/kubelet.crt"}},
		{"relative to the config", "", "/etc/kubernetes/kubelet.yaml", "tlsCertFile: pki/serving.crt\n", []string{"/etc/kubernetes/pki/serving.crt"}},
		// A flag wins over the config, the last of them winning
		{"by flag", "/usr/bin/kubelet\n--tls-cert-file\n/etc/a.crt\n--tls-cert-file=/etc/b.crt", kubeadm, "tlsCertFile: /etc/c.crt\n",
			[]string{"/etc/b.crt"}},
		{"no kubelet running", "", kubeadm, "", nil},
	} {
		got := kubeletCertFile(map[string]string{"args": tt.args, "configPath": tt.configPath, "config": tt.config})
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}
