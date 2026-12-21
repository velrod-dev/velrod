package kube

import "cmp"

// PodView is what of a Pod Explain reads: its phase, whether it's initialized, and its containers' states.
type PodView struct {
	Phase       string
	Initialized bool
	// Sidecars names its init containers whose restartPolicy is Always, which keep running beside the others
	Sidecars   map[string]bool
	Init       []ContainerState
	Containers []ContainerState
}

// ContainerState is one of a Pod's containers, as its status says.
type ContainerState struct {
	Name     string
	Ready    bool
	Started  *bool
	Restarts int32
	// Waiting is why it waits, empty unless it does with a reason
	Waiting string
	// Terminated is how it ended, nil unless it has
	Terminated *Termination
}

// Termination is how a container ended.
type Termination struct {
	Reason   string
	ExitCode int32
}

// PodState is how a Pod is, as kubectl says it.
type PodState struct {
	ReadyContainers int
	// Restarts are its containers' and its sidecars', or its init containers' while they haven't all run
	Restarts int32
	// Reason says why a container isn't running, as the kubelet gives it, such as CrashLoopBackOff, or
	// Init:ImagePullBackOff for an init container
	Reason string
}

// Explain says how the Pod is, as kubectl does. A Pod is initializing until each init container has run, or, for a
// sidecar, has started. The first that hasn't says why, as Init:ImagePullBackOff, Init:CrashLoopBackOff or Init:Error:
// while the Pod initializes, and after, for a sidecar that crashed, unless a container says more. While it initializes,
// its restarts are its init containers'; after, they're its containers' and its sidecars'.
func Explain(p PodView) PodState {
	var s PodState
	initializing, initReason := false, ""
	var initRestarts, sidecarRestarts, restarts int32
	for _, c := range p.Init {
		initRestarts += c.Restarts
		if p.Sidecars[c.Name] {
			sidecarRestarts += c.Restarts
		}
		if t := c.Terminated; (t != nil && t.ExitCode == 0) || (p.Sidecars[c.Name] && c.Started != nil && *c.Started) {
			continue
		}
		if c.Waiting != "" && c.Waiting != "PodInitializing" {
			initReason = "Init:" + c.Waiting
		} else if t := c.Terminated; t != nil {
			initReason = "Init:" + cmp.Or(t.Reason, "Error")
		}
		initializing = !p.Initialized
		break
	}
	for _, c := range p.Containers {
		restarts += c.Restarts
		if c.Ready {
			s.ReadyContainers++
		}
		if c.Waiting != "" && s.Reason == "" {
			s.Reason = c.Waiting
		} else if t := c.Terminated; t != nil && t.Reason != "" && s.Reason == "" && p.Phase == "Running" {
			s.Reason = t.Reason
		}
	}
	s.Restarts = sidecarRestarts + restarts
	if initializing {
		s.Restarts, s.Reason = initRestarts, cmp.Or(initReason, s.Reason)
	} else if s.Reason == "" {
		s.Reason = initReason
	}
	return s
}
