package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/velrod-dev/velrod/apps/server/internal/projects"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// shared is what references to the project's own variables name in place of a service, as in ${{shared.LOG_LEVEL}}. No
// service gets it as its hostname.
const shared = "shared"

// The variables Velrod has for every service, for others and itself to refer to, unless it has one of that name
const (
	hostVariable   = "VELROD_HOST"
	portVariable   = "VELROD_PORT"
	domainVariable = "VELROD_DOMAIN"
)

// reference is a variable that another's value takes in, written ${{from.key}}: from is a service's hostname, shared, or
// empty for the service's own.
type reference struct{ from, key string }

func (r reference) String() string {
	if r.from == "" {
		return r.key
	}
	return r.from + "." + r.key
}

const referenceStart, referenceEnd = "${{", "}}"

// What's between them. Any name can stand for the service, so one that isn't its hostname is told what that is
var referencePattern = regexp.MustCompile(`^\s*(?:([^.\s][^.]*)\.)?([A-Za-z_][A-Za-z0-9_]*)\s*$`)

// replaceReferences is the value with what with gives for each reference in place of it. An error continues the variable's
// name, as every one about a variable does.
func replaceReferences(value string, with func(reference) (string, error)) (string, error) {
	var out strings.Builder
	for {
		before, after, found := strings.Cut(value, referenceStart)
		out.WriteString(before)
		if !found {
			return out.String(), nil
		}
		inside, rest, closed := strings.Cut(after, referenceEnd)
		m := referencePattern.FindStringSubmatch(inside)
		if !closed || m == nil {
			return "", errors.New("has a ${{ that doesn't refer to a variable, as ${{postgres.DATABASE_URL}} does")
		}
		v, err := with(reference{m[1], m[2]})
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

// source is what references to a service take their values from.
type source struct {
	id             uuid.UUID
	name, hostname string
	// port is its first, and domain its first, 0 and empty without any
	port   int
	domain string
	// variables are values once filled, and may refer to others until then
	variables map[string]string
	filled    bool
	// uses are the hostnames its variables refer to, as they were written
	uses []string
	// deploying is whether these are of a release on its way, and deployed whether they're of a release at all
	deploying, deployed bool
	// deleting is whether it's going, so nothing can refer to it any more
	deleting bool
}

// asWritten sets the source's variables to ones not filled in yet.
func (s *source) asWritten(vars map[string]string) {
	s.variables, s.filled, s.uses = vars, false, usesOf(vars, s.hostname)
}

// usesOf are the hostnames of the other services the variables refer to, in order.
func usesOf(vars map[string]string, own string) (hosts []string) {
	for _, v := range vars {
		for _, r := range referencesIn(v) {
			if r.from != "" && r.from != shared && r.from != own {
				hosts = append(hosts, r.from)
			}
		}
	}
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

// given is what Velrod has for the service under the key.
func (s source) given(key string) (string, error) {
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
	}
	return "", fmt.Errorf("which %s doesn't have", s.name)
}

// lookup is what a project's variables can refer to: its services, by hostname, and its shared variables.
type lookup struct {
	services map[string]source
	shared   map[string]string
	// known are the values worked out so far, so none is twice, however many refer to it
	known map[reference]string
}

// value is what the reference stands for, reached through those in within. An error continues what it is.
func (l *lookup) value(r reference, within []reference) (string, error) {
	if v, ok := l.known[r]; ok {
		return v, nil
	}
	if r.from == shared {
		if v, ok := l.shared[r.key]; ok {
			return v, nil
		}
		return "", errors.New("which isn't one of the project's shared variables")
	}
	s, ok := l.services[r.from]
	if named := l.services[HostnameFor(r.from)]; !ok && named.name != "" && !named.deleting {
		return "", fmt.Errorf("but references to %s start with its address, %s", named.name, named.hostname)
	}
	if !ok || s.deleting {
		return "", fmt.Errorf("but the project has no service at %s", r.from)
	}
	v, ok := s.variables[r.key]
	switch {
	case !ok:
		return s.given(r.key)
	case s.filled:
		return v, nil
	case slices.Contains(within, r):
		return "", errors.New("which leads back to it")
	}
	v, err := l.fill(v, append(within, r))
	if err != nil {
		return "", fmt.Errorf("which %w", err)
	}
	l.known[r] = v
	return v, nil
}

// fill is the value of the last of within, with every reference in it filled in.
func (l *lookup) fill(value string, within []reference) (string, error) {
	self := within[len(within)-1]
	filled, err := replaceReferences(value, func(written reference) (string, error) {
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
	if err == nil && len(filled) > maxValue {
		return "", fmt.Errorf("has more than %d KiB with what it refers to", maxValue>>10)
	}
	return filled, err
}

// variablesOf are the service's variables with their references filled in. Each that can't be is reported under variables.
func (l *lookup) variablesOf(hostname string, errs *validation.Errors) map[string]string {
	vars := l.services[hostname].variables
	filled := make(map[string]string, len(vars))
	for _, key := range slices.Sorted(maps.Keys(vars)) {
		v, err := l.fill(vars[key], []reference{{hostname, key}})
		if err != nil {
			errs.Add("variables."+key, err.Error())
			continue
		}
		filled[key] = v
	}
	checkVariables(filled, errs)
	return filled
}

// unfilled says in a sentence why variablesOf couldn't fill a service's variables in, by the first of errs, empty for none.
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

// used are the services that the one at hostname refers to, by hostname.
func (l *lookup) used(hostname string) (out []source) {
	for _, host := range l.services[hostname].uses {
		if s, ok := l.services[host]; ok && !s.deleting {
			out = append(out, s)
		}
	}
	return out
}

// awaited are the services the one at hostname refers to that are on their way, but for those that refer back to it, if
// through others on theirs, as neither could wait for the other.
func (l *lookup) awaited(hostname string) (names []string) {
	for _, s := range l.used(hostname) {
		if s.deploying && !l.leads(s, hostname, map[string]bool{}) {
			names = append(names, s.name)
		}
	}
	return names
}

// leads reports whether the source refers to the service at hostname, if through others on their way.
func (l *lookup) leads(from source, hostname string, seen map[string]bool) bool {
	seen[from.hostname] = true
	return slices.ContainsFunc(from.uses, func(host string) bool {
		next := l.services[host]
		return host == hostname || next.deploying && !seen[host] && l.leads(next, hostname, seen)
	})
}

// taken is what each reference in the service's variables to something outside it comes to, for changed to tell which did.
// It's asked once variablesOf has filled them all in.
func (l *lookup) taken(hostname string) map[string]string {
	out := map[string]string{}
	for _, v := range l.services[hostname].variables {
		for _, r := range referencesIn(v) {
			if r.from != "" && r.from != hostname {
				out[r.String()], _ = l.value(r, nil)
			}
		}
	}
	return out
}

// changed says in a sentence which of the service's variables, filled in as now, have other values than its release has, and
// what they take that did, though none was written anew.
func (l *lookup) changed(hostname string, now map[string]string, was releaseSecrets) string {
	taken := l.taken(hostname)
	var keys, from []string
	for _, key := range slices.Sorted(maps.Keys(now)) {
		if now[key] == was.variables[key] {
			continue
		}
		keys = append(keys, key)
		for _, r := range referencesIn(l.services[hostname].variables[key]) {
			value, outside := taken[r.String()]
			if !outside || value == was.taken[r.String()] {
				continue
			}
			name := l.services[r.from].name
			if r.from == shared {
				name = "the project's shared variables"
			}
			if !slices.Contains(from, name) {
				from = append(from, name)
			}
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

// lookups are what the projects' variables can refer to, by project, as their services' drafts have them.
func (s *Store) lookups(ctx context.Context, q querier, projectIDs []uuid.UUID) (map[uuid.UUID]*lookup, error) {
	out := make(map[uuid.UUID]*lookup, len(projectIDs))
	for _, id := range projectIDs {
		out[id] = &lookup{services: map[string]source{}, known: map[reference]string{}}
	}
	type one struct {
		source
		project uuid.UUID
	}
	rows, _ := q.Query(ctx, `SELECT s.project_id, s.id, s.name, s.hostname, s.deleting, coalesce((st.settings -> 'ports' -> 0 ->> 'number')::integer, 0),
			coalesce((SELECT d.hostname FROM domains d WHERE d.service_id = s.id AND d.environment_id = e.id ORDER BY d.created_at, d.id LIMIT 1), '')
		FROM services s JOIN environments e ON e.project_id = s.project_id AND e.name = $2
			JOIN service_settings st ON st.service_id = s.id AND st.environment_id = e.id
		WHERE s.project_id = ANY($1)`, projectIDs, projects.Production)
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (o one, err error) {
		err = row.Scan(&o.project, &o.id, &o.name, &o.hostname, &o.deleting, &o.port, &o.domain)
		return o, err
	})
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(list))
	for i, o := range list {
		ids[i] = o.id
	}
	vars, err := s.draftVariables(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	for _, o := range list {
		o.asWritten(vars[o.id])
		out[o.project].services[o.hostname] = o.source
	}
	shared, err := s.sharedVariables(ctx, q, projectIDs)
	for id, vars := range shared {
		out[id].shared = vars
	}
	return out, err
}

// deployedLookup is what the variables of a release of the project can refer to: what each service's release on its way has,
// or else its live one, or its draft until it has either.
func (s *Store) deployedLookup(ctx context.Context, tx pgx.Tx, project uuid.UUID) (*lookup, error) {
	all, err := s.lookups(ctx, tx, []uuid.UUID{project})
	if err != nil {
		return nil, err
	}
	l := all[project]
	var ids []uuid.UUID
	for _, src := range l.services {
		ids = append(ids, src.id)
	}
	live, latest, err := s.currentReleases(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	by := map[string]*Release{}
	var releaseIDs []uuid.UUID
	for host, src := range l.services {
		r := standing(live[src.id], latest[src.id])
		if r != nil {
			by[host] = r
			releaseIDs = append(releaseIDs, r.ID)
		}
	}
	kept, err := s.releaseSecrets(ctx, tx, releaseIDs)
	if err != nil {
		return nil, err
	}
	for host, r := range by {
		src, has := l.services[host], kept[r.ID]
		src.asWritten(has.written)
		if has.variables != nil {
			src.variables, src.filled = has.variables, true
		}
		src.port, src.deploying, src.deployed = mainPort(r.Settings.Ports), !r.Status.Done(), true
		l.services[host] = src
	}
	return l, nil
}

// checkReferences checks that every reference of the service's draft, whose variables these are, leads to a value, as it's
// saved in tx. A *validation.Error names each that doesn't.
func (s *Store) checkReferences(ctx context.Context, tx pgx.Tx, id uuid.UUID, vars map[string]string) error {
	if !refer(vars) {
		return nil
	}
	var project uuid.UUID
	var hostname string
	if err := tx.QueryRow(ctx, `SELECT project_id, hostname FROM services WHERE id = $1`, id).Scan(&project, &hostname); err != nil {
		return err
	}
	all, err := s.lookups(ctx, tx, []uuid.UUID{project})
	if err != nil {
		return err
	}
	var errs validation.Errors
	all[project].variablesOf(hostname, &errs)
	return errs.Err()
}

// awaiting is why a release doesn't begin yet: these services, which its variables refer to, are on their way.
type awaiting struct{ services []string }

func (a *awaiting) Error() string { return prose.JoinAnd(a.services) + " must deploy first" }

// fillIn fills in the references in the variables of the release r is of, as its deploy begins in tx, with what the services
// they name have by now. It returns an *awaiting while one of them is on its way. What it can't fill in is r's problem, for
// its deploy to end with. A release of an earlier one's variables has them filled in already.
func (s *Store) fillIn(ctx context.Context, tx pgx.Tx, r *run, project, release uuid.UUID) error {
	kept, err := s.releaseSecrets(ctx, tx, []uuid.UUID{release})
	if err != nil || kept[release].variables != nil {
		return err
	}
	l, err := s.deployedLookup(ctx, tx, project)
	if err != nil {
		return err
	}
	var hostname string
	var settings Settings
	if err := tx.QueryRow(ctx, `SELECT s.hostname, r.settings FROM releases r JOIN services s ON s.id = r.service_id WHERE r.id = $1`, release).
		Scan(&hostname, &settings); err != nil {
		return err
	}
	// Its own are the release's, whichever other of the service's there is
	own := l.services[hostname]
	own.asWritten(kept[release].written)
	own.port = mainPort(settings.Ports)
	l.services[hostname] = own
	if names := l.awaited(hostname); len(names) > 0 {
		return &awaiting{names}
	}
	var errs validation.Errors
	filled := l.variablesOf(hostname, &errs)
	if why := unfilled(errs); why != "" {
		r.problem = &failure{why}
		return nil
	}
	for _, u := range l.used(hostname) {
		if !u.deployed {
			r.absent = append(r.absent, u.name)
		}
	}
	_, err = tx.Exec(ctx, `UPDATE releases SET variables = $2, draft_variables = $3 WHERE id = $1`, release,
		s.sealAs(filled, releaseLabel(release, "variables")),
		s.sealAs(draftVariables{own.variables, l.taken(hostname)}, releaseLabel(release, "draft-variables")))
	return err
}
