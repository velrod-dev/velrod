package kube

import corev1 "k8s.io/api/core/v1"

// ViewOf is what of a Pod, as client-go has it, Explain reads.
func ViewOf(p *corev1.Pod) PodView {
	v := PodView{Phase: string(p.Status.Phase), Sidecars: map[string]bool{}}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodInitialized {
			v.Initialized = c.Status == corev1.ConditionTrue
		}
	}
	for _, c := range p.Spec.InitContainers {
		v.Sidecars[c.Name] = c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways
	}
	v.Init, v.Containers = statesOf(p.Status.InitContainerStatuses), statesOf(p.Status.ContainerStatuses)
	return v
}

func statesOf(list []corev1.ContainerStatus) []ContainerState {
	states := make([]ContainerState, len(list))
	for i, c := range list {
		states[i] = ContainerState{Name: c.Name, Ready: c.Ready, Started: c.Started, Restarts: c.RestartCount}
		if w := c.State.Waiting; w != nil {
			states[i].Waiting = w.Reason
		}
		if t := c.State.Terminated; t != nil {
			states[i].Terminated = &Termination{Reason: t.Reason, ExitCode: t.ExitCode}
		}
	}
	return states
}
