package services

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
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

// stream is one container's log being followed.
type stream struct {
	// run is the ID of the container's run it got to, as a restart makes a new one, and whole whether a read of it that
	// began once it was over reached its end, so has all of it
	run   string
	whole bool
	// next is where the next read goes on from
	next    place
	reading bool
}

// ended is how a read of a stream ended, as the stream then is.
type ended struct {
	key   string
	next  place
	whole bool
}

// place is how far a container's log was passed on: to a time, and how many of the lines of that time, as lines printed
// together can share one.
type place struct {
	at    time.Time
	lines int
}

// followReplicas sends the lines of every container of the services' Pods, or only's, as they print them: each
// container's lines from since, or its last backlogLines, of its run before it restarted too, then each new one.
// Pre-deploy commands' Pods count as their service's. It lists the Pods every few seconds, so a new replica is followed
// too, and a container that restarted, or whose read broke off, goes on from where the last read got to. Lines of
// different replicas arrive as they're read, not in time order. It returns once ctx ends or send fails.
func followReplicas(ctx context.Context, clients kubernetes.Interface, namespace string, only *uuid.UUID, since time.Time,
	send func(AppLine) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := make(chan AppLine, 256)
	done := make(chan ended)
	streams := map[string]*stream{}

	// read sends the container's lines of its run before, if it has one, and of the one it's on, if it's on one, which is
	// over or not
	read := func(pod, container string, service uuid.UUID, next place, tail *int64, before, now, over bool) {
		pass := func(at time.Time, text string) bool {
			select {
			case lines <- AppLine{At: at, ServiceID: service, Replica: pod, Text: text}:
				return true
			case <-ctx.Done():
				return false
			}
		}
		whole := true
		if before {
			next, whole = readContainer(ctx, clients, namespace, pod, container, true, next, tail, pass)
		}
		// A read of the run before that broke off is gone on from first, as this one's lines come after
		if now && whole {
			next, whole = readContainer(ctx, clients, namespace, pod, container, false, next, tail, pass)
		}
		select {
		case done <- ended{key: pod + "/" + container, next: next, whole: whole && over}:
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
				// Waiting to start, a container is on no run, and has nothing to read unless it ran before
				run, before, now := c.ContainerID, c.LastTerminationState.Terminated, c.State.Waiting == nil
				if !now {
					if before == nil {
						continue
					}
					run = before.ContainerID
				}
				key, start := pod.Name+"/"+c.Name, place{at: since}
				s := streams[key]
				if s == nil {
					s = &stream{next: start}
					streams[key] = s
				}
				if s.reading || s.run == run && s.whole {
					continue
				}
				// Until a read passes on a line, the next is its first
				var tail *int64
				if s.next == start {
					tail = new(backlogLines)
				}
				s.run, s.whole, s.reading = run, false, true
				go read(pod.Name, c.Name, service, s.next, tail, before != nil, now, c.State.Running == nil)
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
			s := streams[e.key]
			s.next, s.whole, s.reading = e.next, e.whole, false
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

// readContainer passes on the lines of one container's log with their times, from from or its last tail lines, until line
// says stop or the log ends: of the run it's on, as it prints them, or, with previous, of the one before. It returns
// where the read after it goes on from, and whether it reached the log's end, as it has of one that's gone.
func readContainer(ctx context.Context, clients kubernetes.Interface, namespace, pod, container string, previous bool, from place,
	tail *int64, line func(at time.Time, text string) bool) (next place, whole bool) {
	next = from
	defer func() {
		if tail != nil && next.lines >= int(*tail) {
			// All of one time, so it may have begun part way through that time's lines: none of them are passed on again
			next.lines = math.MaxInt
		}
	}()
	opts := &corev1.PodLogOptions{Container: container, Previous: previous, Follow: !previous, Timestamps: true, TailLines: tail}
	if !from.at.IsZero() {
		opts.SinceTime = &metav1.Time{Time: from.at}
	}
	body, err := clients.CoreV1().Pods(namespace).GetLogs(pod, opts).Stream(ctx)
	if err != nil {
		// Refused, there's no log to read; anything else, there may be
		return next, k8serrors.IsBadRequest(err) || k8serrors.IsNotFound(err)
	}
	defer func() { _ = body.Close() }()
	r := bufio.NewReaderSize(body, 64<<10)
	passed := from.lines
	for {
		raw, err := readLine(r)
		// Cut off as the connection broke, not at the log's end, so the next read has the line whole
		if err != nil && !errors.Is(err, io.EOF) {
			return next, false
		}
		at, text := splitTimestamp(raw)
		switch {
		case raw == "" || noLog(raw):
		// The API takes from in whole seconds, so what it gives can start with lines passed on already
		case !at.IsZero() && at.Before(from.at):
		case passed > 0 && at.Equal(from.at):
			passed--
		default:
			if !at.IsZero() {
				if !at.Equal(next.at) {
					next = place{at: at}
				}
				next.lines++
			}
			if !line(at, text) {
				return next, false
			}
		}
		if err != nil {
			return next, true
		}
	}
}

// noLog reports whether what a log's request gave is the kubelet saying it no longer has the log, which it answers with
// as the log itself.
func noLog(text string) bool { return strings.HasPrefix(text, "unable to retrieve container logs") }

// readLine reads up to the next newline, keeping at most maxLineBytes of it. An error comes with what there was after the
// last newline.
func readLine(r *bufio.Reader) (string, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		line = append(line, chunk[:min(len(chunk), maxLineBytes-len(line))]...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return string(bytes.TrimRight(line, "\r\n")), err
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
