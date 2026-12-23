package api

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/velrod-dev/velrod/apps/server/internal/domains"
	"github.com/velrod-dev/velrod/apps/server/internal/setup"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

type fakeDomains struct {
	domain domains.Domain
	in     domains.InCluster
	err    error
	added  domains.New
	port   int
	set    []string
}

func (f *fakeDomains) Add(_ context.Context, _ uuid.UUID, n domains.New) (domains.Domain, error) {
	f.added = n
	return f.domain, f.err
}

func (f *fakeDomains) SetPort(_ context.Context, _ uuid.UUID, port int) (domains.Domain, error) {
	f.port = port
	return f.domain, f.err
}

func (f *fakeDomains) Check(context.Context, uuid.UUID) (domains.Domain, error) {
	return f.domain, f.err
}
func (f *fakeDomains) Remove(context.Context, uuid.UUID) error { return f.err }

func (f *fakeDomains) InCluster(context.Context, uuid.UUID) (domains.InCluster, error) {
	return f.in, nil
}

func (f *fakeDomains) SetBase(_ context.Context, _ uuid.UUID, domain string, c domains.Certificate) error {
	f.set = append(f.set, domain+" "+string(c))
	return f.err
}

func (f *fakeDomains) RemoveBase(context.Context, uuid.UUID) error {
	f.set = append(f.set, "removed")
	return f.err
}

func TestDomains(t *testing.T) {
	at := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	f := &fakeDomains{domain: domains.Domain{ID: uuid.New(), Hostname: "shop.example.com", Port: 9001, Certificate: domains.Public, Status: domains.StatusNoDNS,
		Message: "It has no DNS record yet.", Records: []domains.Record{{Type: "A", Name: "shop.example.com", Value: "203.0.113.7"}},
		DNS: &domains.DNS{Leads: domains.Elsewhere, Addresses: []netip.Addr{netip.MustParseAddr("198.51.100.4")}, CheckedAt: &at}}}
	h := handler(Stores{Domains: f, Gateways: &fakeGateways{gateway: setup.Gateway{Installed: true}}})
	service, domain, base := "/api/v1/services/"+uuid.NewString()+"/domains", "/api/v1/domains/"+uuid.NewString(), "/api/v1/clusters/"+uuid.NewString()+"/gateway/base-domain"
	for _, tc := range []struct {
		method, path, body string
		status             int
		want               string
	}{
		{http.MethodPost, service, `{"hostname":"shop.example.com","port":9001}`, http.StatusCreated, `"records":[{"name":"shop.example.com","type":"A","value":"203.0.113.7"}]`},
		{http.MethodPost, service, `{}`, http.StatusCreated, `"dns":{"addresses":["198.51.100.4"],"checkedAt":"2026-12-23T12:00:00Z","leads":"elsewhere"}`},
		{http.MethodPatch, domain, `{"port":3000}`, http.StatusOK, `"status":"no_dns"`},
		{http.MethodPost, domain + "/check", "", http.StatusAccepted, `"port":9001`},
		{http.MethodDelete, domain, "", http.StatusNoContent, ""},
		{http.MethodPut, base, `{"domain":"apps.example.com","certificate":"private"}`, http.StatusOK, `"installed":true`},
		{http.MethodDelete, base, "", http.StatusOK, `"installed":true`},
	} {
		rec := do(t, h, tc.method, tc.path, tc.body)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		if tc.path == service && tc.body != "{}" && f.added != (domains.New{Hostname: "shop.example.com", Port: 9001, Certificate: domains.Public}) {
			t.Errorf("added %+v", f.added)
		}
	}
	if f.added.Hostname != "" || f.port != 3000 || strings.Join(f.set, ",") != "apps.example.com private,removed" {
		t.Errorf("added %+v, port %d, base %q", f.added, f.port, f.set)
	}

	f.in = domains.InCluster{Count: 3, Base: &domains.Base{Domain: "apps.example.com", Certificate: domains.Public, Generated: 2}, Suggested: domains.Private, Authority: "-----BEGIN"}
	rec := do(t, h, http.MethodGet, strings.TrimSuffix(base, "/base-domain"), "")
	for _, want := range []string{`"domains":3`, `"suggestedCertificate":"private"`, `"generated":2`, `"authority":"-----BEGIN"`, `"domain":"apps.example.com"`, `"records":[]`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("the gateway lacks %s: %s", want, rec.Body.String())
		}
	}
}

func TestDomainRefusals(t *testing.T) {
	service, domain, base := "/api/v1/services/"+uuid.NewString()+"/domains", "/api/v1/domains/"+uuid.NewString(), "/api/v1/clusters/"+uuid.NewString()+"/gateway/base-domain"
	for name, tc := range map[string]struct {
		err    error
		method string
		path   string
		body   string
		status int
		want   string
	}{
		"invalid":           {&validation.Error{Fields: []validation.FieldError{{Field: "hostname", Message: "must be a domain"}}}, http.MethodPost, service, `{"hostname":"x"}`, http.StatusBadRequest, "must be a domain"},
		"taken":             {&domains.TakenError{Hostname: "a.test", Service: "web", Project: "Shop"}, http.MethodPost, service, `{"hostname":"a.test"}`, http.StatusConflict, "a.test leads to web in Shop already"},
		"no public traffic": {domains.ErrNoPublicTraffic, http.MethodPost, service, `{}`, http.StatusConflict, "takes no public traffic"},
		"no base domain":    {domains.ErrNoBaseDomain, http.MethodPost, service, `{}`, http.StatusConflict, "no base domain"},
		"no service":        {domains.ErrServiceNotFound, http.MethodPost, service, `{}`, http.StatusNotFound, "service"},
		"being deleted":     {domains.ErrDeleting, http.MethodPatch, domain, `{}`, http.StatusConflict, "being deleted"},
		"no domain":         {domains.ErrNotFound, http.MethodPatch, domain, `{}`, http.StatusNotFound, "Domain not found"},
		"none to check":     {domains.ErrNotFound, http.MethodPost, domain + "/check", "", http.StatusNotFound, "Domain not found"},
		"none to remove":    {domains.ErrNotFound, http.MethodDelete, domain, "", http.StatusNotFound, "Domain not found"},
		"no cluster":        {domains.ErrClusterNotFound, http.MethodPut, base, `{"domain":"a.test","certificate":"public"}`, http.StatusNotFound, "luster"},
		"base taken":        {&domains.TakenError{Hostname: "a.test", Service: "web", Project: "Shop"}, http.MethodPut, base, `{"domain":"a.test","certificate":"public"}`, http.StatusConflict, "already"},
		"no base to remove": {domains.ErrNoPublicTraffic, http.MethodDelete, base, "", http.StatusConflict, "no public traffic"},
		"Velrod's fault":    {errors.New("the database is away"), http.MethodDelete, domain, "", http.StatusInternalServerError, ""},
	} {
		rec := do(t, handler(Stores{Domains: &fakeDomains{err: tc.err}, Gateways: &fakeGateways{}}), tc.method, tc.path, tc.body)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
}
