package metrics

import "testing"

func TestLinuxAtLeast(t *testing.T) {
	for release, want := range map[string]bool{
		"6.12.118+deb13-cloud-amd64": true,
		"6.3.0":                      true,
		"6.2.16-arch1-1":             false,
		"5.15.0-130-generic":         false,
		"7.0":                        true,
		"6.3-rc1":                    true,
		"":                           false,
		"linux":                      false,
	} {
		if got := linuxAtLeast(release, 6, 3); got != want {
			t.Errorf("linuxAtLeast(%q, 6, 3) = %v, want %v", release, got, want)
		}
	}
}

func TestUserNamespaces(t *testing.T) {
	node := func(kernel string, defaultHandler, runc bool) kubeNode {
		var k kubeNode
		k.Status.NodeInfo.KernelVersion = kernel
		k.Status.RuntimeHandlers = make([]struct {
			Name     string `json:"name"`
			Features struct {
				UserNamespaces bool `json:"userNamespaces"`
			} `json:"features"`
		}, 2)
		k.Status.RuntimeHandlers[0].Features.UserNamespaces = defaultHandler
		k.Status.RuntimeHandlers[1].Name, k.Status.RuntimeHandlers[1].Features.UserNamespaces = "runc", runc
		return k
	}
	for _, c := range []struct {
		node kubeNode
		want bool
	}{
		{node("6.12.118+deb13-cloud-amd64", true, true), true},
		{node("5.15.0-130-generic", true, true), false},
		// Only the default handler runs Velrod's Pods
		{node("6.12.118+deb13-cloud-amd64", false, true), false},
		{kubeNode{}, false},
	} {
		if got := c.node.userNamespaces(); got != c.want {
			t.Errorf("%+v: %v, want %v", c.node.Status, got, c.want)
		}
	}
}
