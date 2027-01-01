package services

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// shared is what references to the project's own variables name in place of a service, as in ${{shared.LOG_LEVEL}}. No new
// service gets it as its hostname, but an older one can have it, so they go by ofProject, which no reference can spell.
const shared, ofProject = "shared", ".shared"

// The variables Velrod has for every service, for others and itself to refer to, unless it has one of that name
const (
	hostVariable   = "VELROD_HOST"
	portVariable   = "VELROD_PORT"
	domainVariable = "VELROD_DOMAIN"
	// Of a bucket alone: its endpoint at its first domain, named as its others are
	publicEndpointVariable = "PUBLIC_ENDPOINT"
)

// reference is a variable that another's value takes in, written ${{from.key}}: from is a service's hostname, ofProject, or
// empty for the service's own.
type reference struct{ from, key string }

func (r reference) String() string {
	switch r.from {
	case "":
		return r.key
	case ofProject:
		return shared + "." + r.key
	}
	return r.from + "." + r.key
}

const referenceStart, referenceEnd = "${{", "}}"

// What's between them. Any name can stand for the service, so one that isn't its hostname is told what that is
var referencePattern = regexp.MustCompile(`^\s*(?:([^.\s][^.]*)\.)?([A-Za-z_][A-Za-z0-9_]*)\s*$`)

// replaceReferences is the value with what with gives for each reference in place of it, given up on once that's more than a
// variable can have. An error continues the variable's name, as every one about a variable does.
func replaceReferences(value string, with func(reference) (string, error)) (string, error) {
	var out strings.Builder
	for {
		before, after, found := strings.Cut(value, referenceStart)
		out.WriteString(before)
		if out.Len() > maxValue {
			return "", fmt.Errorf("has more than %d KiB with what it refers to", maxValue>>10)
		}
		if !found {
			return out.String(), nil
		}
		inside, rest, closed := strings.Cut(after, referenceEnd)
		m := referencePattern.FindStringSubmatch(inside)
		if !closed || m == nil {
			return "", errors.New("has a ${{ that doesn't refer to a variable, as ${{postgres.DATABASE_URL}} does")
		}
		r := reference{m[1], m[2]}
		if r.from == shared {
			r.from = ofProject
		}
		v, err := with(r)
		if err != nil {
			return "", err
		}
		out.WriteString(v)
		value = rest
	}
}

// References are the variables the value refers to, as host.KEY, shared.KEY, or KEY for the service's own.
func References(value string) []string {
	out := []string{}
	for _, r := range referencesIn(value) {
		if s := r.String(); !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func referencesIn(value string) (out []reference) {
	_, _ = replaceReferences(value, func(r reference) (string, error) {
		out = append(out, r)
		return "", nil
	})
	return out
}

// refer reports whether any of the variables may refer to another.
func refer(vars map[string]string) bool {
	for _, v := range vars {
		if strings.Contains(v, referenceStart) {
			return true
		}
	}
	return false
}

// source is a service as references to it find it: its draft, or, for a release's variables, the release it goes by.
type source struct {
	id, project    uuid.UUID
	name, hostname string
	// port is its first, and domain its first, 0 and empty without any
	port   int
	domain string
	bucket bool
	// written are its variables as they were written, and variables their values, nil until they're filled in
	written, variables map[string]string
	// release is the one it goes by, nil for a draft
	release *Release
	// deleting is whether it's going, so nothing can refer to it any more
	deleting bool
}

// deploying is whether what it has is on its way.
func (s *source) deploying() bool { return s.release != nil && !s.release.Status.Done() }

// given is what Velrod has for the service under the key.
func (s *source) given(key string) (string, error) {
	switch key {
	case hostVariable:
		return s.hostname, nil
	case portVariable:
		if s.port == 0 {
			return "", fmt.Errorf("but %s listens on no port", s.name)
		}
		return strconv.Itoa(s.port), nil
	case domainVariable:
		if s.domain == "" {
			return "", fmt.Errorf("but %s has no domain", s.name)
		}
		return s.domain, nil
	case publicEndpointVariable:
		if !s.bucket {
			break
		}
		domain, err := s.given(domainVariable)
		return publicEndpoint(domain), err
	}
	return "", fmt.Errorf("which %s doesn't have", s.name)
}

// lookup is what a project's variables can refer to: its services, by hostname, and its shared variables.
type lookup struct {
	services map[string]*source
	shared   map[string]string
	// known are the values worked out so far, so none is twice, however many refer to it
	known map[reference]string
}

// value is what the reference stands for, reached through those in within. An error continues what it is.
func (l *lookup) value(r reference, within []reference) (string, error) {
	if v, ok := l.known[r]; ok {
		return v, nil
	}
	if r.from == ofProject {
		if v, ok := l.shared[r.key]; ok {
			return v, nil
		}
		return "", errors.New("which isn't one of the project's shared variables")
	}
	s := l.services[r.from]
	if s == nil || s.deleting {
		if named := l.services[HostnameFor(r.from)]; named != nil && !named.deleting {
			return "", fmt.Errorf("but references to %s start with its address, %s", named.name, named.hostname)
		}
		return "", fmt.Errorf("but the project has no service at %s", r.from)
	}
	if v, ok := s.variables[r.key]; ok {
		return v, nil
	}
	written, ok := s.written[r.key]
	switch {
	case !ok:
		return s.given(r.key)
	case slices.Contains(within, r):
		return "", errors.New("which leads back to it")
	}
	v, err := l.fill(written, append(within, r))
	if err != nil {
		return "", fmt.Errorf("which %w", err)
	}
	l.known[r] = v
	return v, nil
}

// fill is the value of the last of within, with every reference in it filled in.
func (l *lookup) fill(value string, within []reference) (string, error) {
	self := within[len(within)-1]
	return replaceReferences(value, func(written reference) (string, error) {
		r := written
		if r.from == "" {
			r.from = self.from
		}
		if r == self {
			return "", errors.New("refers to itself")
		}
		v, err := l.value(r, within)
		if err != nil {
			return "", fmt.Errorf("refers to %s, %w", written, err)
		}
		return v, nil
	})
}

// variablesOf are the source's variables as filled in, with an error under variables for each that can't be.
func (l *lookup) variablesOf(s *source) (map[string]string, validation.Errors) {
	var errs validation.Errors
	filled := make(map[string]string, len(s.written))
	for _, key := range slices.Sorted(maps.Keys(s.written)) {
		v, err := l.fill(s.written[key], []reference{{s.hostname, key}})
		if err != nil {
			errs.Add("variables."+key, err.Error())
			continue
		}
		filled[key] = v
	}
	checkVariables(filled, &errs)
	return filled, errs
}

// unfilled says in a sentence why variablesOf couldn't fill a source's variables in, by the first of errs, empty for none.
func unfilled(errs validation.Errors) string {
	if len(errs) == 0 {
		return ""
	}
	key, ok := strings.CutPrefix(errs[0].Field, "variables.")
	if !ok {
		key = "Its variables"
	}
	return key + " " + errs[0].Message + "."
}

// used are the other services the source's variables refer to, by hostname.
func (l *lookup) used(s *source) (out []*source) {
	for _, v := range s.written {
		for _, r := range referencesIn(v) {
			if u := l.services[r.from]; u != nil && u != s && !u.deleting {
				out = append(out, u)
			}
		}
	}
	slices.SortFunc(out, func(a, b *source) int { return strings.Compare(a.hostname, b.hostname) })
	return slices.Compact(out)
}

// awaited are the services the source refers to that are on their way, but for those that refer back to it, if through
// others on theirs, as neither could wait for the other.
func (l *lookup) awaited(s *source) (names []string) {
	for _, u := range l.used(s) {
		if u.deploying() && !l.leads(u, s, map[*source]bool{}) {
			names = append(names, u.name)
		}
	}
	return names
}

// leads reports whether from refers to to, if through others on their way.
func (l *lookup) leads(from, to *source, seen map[*source]bool) bool {
	seen[from] = true
	return slices.ContainsFunc(l.used(from), func(u *source) bool {
		return u == to || u.deploying() && !seen[u] && l.leads(u, to, seen)
	})
}

// taken is what each reference in the source's variables to something outside it comes to, for changed to tell which did.
// It's asked once variablesOf has filled them all in.
func (l *lookup) taken(s *source) map[string]string {
	out := map[string]string{}
	for _, v := range s.written {
		for _, r := range referencesIn(v) {
			if r.from != "" && r.from != s.hostname {
				out[r.String()], _ = l.value(r, nil)
			}
		}
	}
	return out
}

// changed says in a sentence which of the source's variables, filled in as now, have other values than its release has,
// though they're written the same, and what they take that has. It's empty when none does.
func (l *lookup) changed(s *source, now map[string]string, was releaseSecrets) string {
	var keys, from []string
	for _, key := range slices.Sorted(maps.Keys(now)) {
		if now[key] != was.variables[key] {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	taken := l.taken(s)
	for _, ref := range slices.Sorted(maps.Keys(taken)) {
		if taken[ref] == was.taken[ref] {
			continue
		}
		name := "the project's shared variables"
		if host, _, _ := strings.Cut(ref, "."); host != shared {
			name = l.services[host].name
		}
		if !slices.Contains(from, name) {
			from = append(from, name)
		}
	}
	if len(keys) > 3 {
		keys = append(keys[:2:2], fmt.Sprintf("%d more", len(keys)-2))
	}
	what := prose.JoinAnd(keys)
	if len(from) == 0 {
		return fmt.Sprintf("What %s %s to has changed.", what, prose.Agree(len(keys), "refers", "refer"))
	}
	return fmt.Sprintf("What %s %s from %s has changed.", what, prose.Agree(len(keys), "takes", "take"), prose.JoinAnd(from))
}
