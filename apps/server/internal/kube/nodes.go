package kube

import (
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// UserNamespaces reports whether a node can run Pods in user namespaces of their own: its runtime's default handler
// supports them, as the kubelet reports, and it runs Linux 6.3 or later, the first to idmap the tmpfs mounts Secrets
// come in (kubernetes.io/docs/concepts/workloads/pods/user-namespaces, checked 2026-12-20).
func UserNamespaces(defaultHandler bool, kernel string) bool {
	return defaultHandler && linuxAtLeast(kernel, 6, 3)
}

// NodeUserNamespaces is UserNamespaces of a Node as client-go has it.
func NodeUserNamespaces(n corev1.Node) bool {
	supported := false
	for _, h := range n.Status.RuntimeHandlers {
		if h.Name == "" && h.Features != nil && h.Features.UserNamespaces != nil {
			supported = *h.Features.UserNamespaces
		}
	}
	return UserNamespaces(supported, n.Status.NodeInfo.KernelVersion)
}

// linuxAtLeast reports whether a kernel's release, such as 6.12.118+deb13-cloud-amd64, is major.minor or later.
func linuxAtLeast(release string, major, minor int) bool {
	parts := strings.SplitN(release, ".", 3)
	if len(parts) < 2 {
		return false
	}
	digits := parts[1]
	if end := strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
		digits = digits[:end]
	}
	gotMajor, err1 := strconv.Atoi(parts[0])
	gotMinor, err2 := strconv.Atoi(digits)
	if err1 != nil || err2 != nil {
		return false
	}
	return gotMajor > major || gotMajor == major && gotMinor >= minor
}
