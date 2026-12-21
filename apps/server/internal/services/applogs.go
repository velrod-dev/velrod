package services

import (
	"bufio"
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/velrod-dev/velrod/apps/server/internal/kube"
	"github.com/velrod-dev/velrod/apps/server/internal/projects"
)

// AppLine is one line a service's replica printed, with when its container printed it.
type AppLine struct {
	At        time.Time
	ServiceID uuid.UUID
	Replica   string
	Text      string
}

const (
	// How often the project's replicas are listed, to follow new ones and ones that restarted
	replicasEvery = 3 * time.Second
	// The most a replica's first read sends from before the stream started
	backlogLines int64 = 500
	// A line longer than this is cut, so one replica can't hold the stream on a single huge line
	maxLineBytes = 16 << 10
)

// Tailer follows what a project's services print, through the deployer's connection to its cluster.
type Tailer struct {
	clusters ClusterGetter
	connect  Connector
}

func NewTailer(clusters ClusterGetter, connect Connector) *Tailer {
	return &Tailer{clusters: clusters, connect: connect}
}

// Tail opens the project's cluster, then follow sends each line its services' replicas print, from since on, until ctx
// ends; only, when set, is the one service to follow. An error before follow is returned means the cluster couldn't
// be reached, as a *kube.LoginError says why.
func (t *Tailer) Tail(ctx context.Context, env projects.Environment, only *uuid.UUID, since time.Time) (follow func(send func(AppLine) error) error, err error) {
	cl, err := t.clusters.Get(ctx, env.ClusterID)
	if err != nil {
		return nil, err
	}
	conn, err := t.connect.Connect(ctx, cl, kube.Deployer)
	if err != nil {
		return nil, err
	}
	return func(send func(AppLine) error) error {
		defer conn.Close()
		return followReplicas(ctx, conn.Clients, env.Namespace, only, since, send)
	}, nil
}

// stream is one container's log being read, and where its lines got to.
type stream struct {
	// containerID is the run of the container it reads; a restart makes a new one, to read from where this left off
	containerID string
	last        time.Time
	reading     bool
}

type ended struct {
	key  string
	last time.Time
}

// followReplicas sends the lines of every container of the services' Pods, or only's, as they print them: each
// container's lines from since, or its last backlogLines, then each new one. Pre-deploy commands' Pods count as their
// service's. It lists the Pods every few seconds, so a new replica, or a container that restarted, is followed from
// where the last read left off, and one that crashed since has its last run read. Lines of different replicas arrive as
// they're read, not in time order. It returns once ctx ends or send fails.
func followReplicas(ctx context.Context, clients kubernetes.Interface, namespace string, only *uuid.UUID, since time.Time,
	send func(AppLine) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := make(chan AppLine, 256)
	done := make(chan ended)
	streams := map[string]*stream{}

	read := func(pod corev1.Pod, service uuid.UUID, container string, from time.Time, tail *int64) {
		last := readContainer(ctx, clients, namespace, pod.Name, container, from, tail, func(at time.Time, text string) bool {
			select {
			case lines <- AppLine{At: at, ServiceID: service, Replica: pod.Name, Text: text}:
				return true
			case <-ctx.Done():
				return false
			}
		})
		select {
		case done <- ended{key: pod.Name + "/" + container, last: last}:
		case <-ctx.Done():
		}
	}

	look := func() error {
		pods, err := clients.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/managed-by=velrod"})
		if err != nil {
			return err
		}
		for _, pod := range pods.Items {
			service := serviceOf(pod)
			if service == uuid.Nil || only != nil && service != *only {
				continue
			}
			for _, c := range pod.Status.ContainerStatuses {
				id := c.ContainerID
				// Waiting for its image has nothing to read; waiting after a crash, its last run's log is still there
				if c.State.Waiting != nil {
					if last := c.LastTerminationState.Terminated; last != nil {
						id = last.ContainerID
					} else {
						id = ""
					}
				}
				if id == "" {
					continue
				}
				key := pod.Name + "/" + c.Name
				s := streams[key]
				switch {
				case s == nil:
					s = &stream{containerID: id, reading: true}
					streams[key] = s
					tail := backlogLines
					go read(pod, service, c.Name, since, &tail)
				case !s.reading && (s.containerID != id || c.State.Running != nil):
					// Restarted or crashed since, or the read of a running one dropped: on from the last line it sent
					s.containerID, s.reading = id, true
					go read(pod, service, c.Name, s.last.Add(time.Nanosecond), nil)
				}
			}
		}
		return nil
	}

	if err := look(); err != nil {
		return err
	}
	ticker := time.NewTicker(replicasEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case line := <-lines:
			if err := send(line); err != nil {
				return err
			}
		case e := <-done:
			if s := streams[e.key]; s != nil {
				s.reading = false
				if e.last.After(s.last) {
					s.last = e.last
				}
			}
		case <-ticker.C:
			// A list that fails, as while the tunnel re-dials, is tried again at the next tick
			_ = look()
		}
	}
}

// serviceOf is the service a Pod runs for, as a replica or its pre-deploy command, uuid.Nil for none.
func serviceOf(pod corev1.Pod) uuid.UUID {
	for _, label := range []string{serviceLabel, preDeployLabel} {
		if id, err := uuid.Parse(pod.Labels[label]); err == nil {
			return id
		}
	}
	return uuid.Nil
}

// readContainer follows one container's log with timestamps, from from or its last tail lines, passing each line on
// until line says stop or the log ends. It returns the time of the last line it passed on.
func readContainer(ctx context.Context, clients kubernetes.Interface, namespace, pod, container string, from time.Time,
	tail *int64, line func(at time.Time, text string) bool) time.Time {
	last := from
	opts := &corev1.PodLogOptions{Container: container, Follow: true, Timestamps: true, TailLines: tail}
	if !from.IsZero() {
		opts.SinceTime = &metav1.Time{Time: from}
	}
	body, err := clients.CoreV1().Pods(namespace).GetLogs(pod, opts).Stream(ctx)
	if err != nil {
		return last
	}
	defer func() { _ = body.Close() }()
	r := bufio.NewReaderSize(body, 64<<10)
	for {
		raw, err := readLine(r)
		if raw != "" {
			at, text := splitTimestamp(raw)
			if !at.IsZero() {
				last = at
			}
			if !line(at, text) {
				return last
			}
		}
		// The end of the log, as the container stopping or the stream dropping, which the next look picks up again
		if err != nil {
			return last
		}
	}
}

// readLine reads up to the next newline, keeping at most maxLineBytes of it, cut at a whole character.
func readLine(r *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		chunk, isPrefix, err := r.ReadLine()
		if b.Len() < maxLineBytes {
			b.Write(chunk[:min(len(chunk), maxLineBytes-b.Len())])
		}
		if err != nil || !isPrefix {
			s := b.String()
			for !utf8.ValidString(s) && len(s) > 0 {
				s = s[:len(s)-1]
			}
			return s, err
		}
	}
}

// splitTimestamp takes the RFC 3339 time the kubelet puts before each line with Timestamps.
func splitTimestamp(raw string) (time.Time, string) {
	stamp, text, ok := strings.Cut(raw, " ")
	if !ok {
		stamp, text = raw, ""
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, raw
	}
	return at, text
}
