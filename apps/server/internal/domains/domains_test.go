package domains

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/dns/dnsmessage"
)

func TestCanonical(t *testing.T) {
	for in, want := range map[string]string{
		"shop.example.com": "shop.example.com", " Shop.Example.COM. ": "shop.example.com", "bücher.example": "xn--bcher-kva.example",
		"a.internal": "a.internal", strings.Repeat("a", 63) + ".example.com": strings.Repeat("a", 63) + ".example.com",
		"https://shop.example.com": "", "shop.example.com/a": "", "shop": "", "": "", "*.example.com": "", "203.0.113.7": "", "2001:db8::1": "",
		"shop.example.com:443": "", "a..example.com": "", "a_b.example.com": "", "-a.example.com": "", strings.Repeat("a", 64) + ".example.com": "",
		"shop example.com": "", "example.123": "",
	} {
		got, ok := canonical(in)
		if ok != (want != "") || ok && got != want {
			t.Errorf("canonical(%q) = %q, %v, want %q", in, got, ok, want)
		}
	}
}

func TestLabelsFor(t *testing.T) {
	id := uuid.MustParse("01a2a41d-7094-7089-9da8-c5f97f119f98")
	long := strings.Repeat("a", 40)
	for _, tc := range []struct {
		hostname, namespace string
		want                []string
	}{
		{"web", "shop-production", []string{"web-shop", "web-shop-7f119f98"}},
		{"web", "their-own", []string{"web-their-own", "web-their-own-7f119f98"}},
		{long, long + "-production", []string{long + "-" + strings.Repeat("a", 13) + "-7f119f98"}},
	} {
		got := labelsFor(tc.hostname, tc.namespace, "production", id)
		if len(got) != len(tc.want)+3 || !slices.Equal(got[:len(tc.want)], tc.want) || len(slices.Compact(slices.Sorted(slices.Values(got)))) != len(got) {
			t.Errorf("labelsFor(%s, %s) = %q, want %q and others", tc.hostname, tc.namespace, got, tc.want)
		}
		for _, l := range got {
			if name, ok := canonical(l + ".example.com"); !ok || name != l+".example.com" {
				t.Errorf("%q isn't a label", l)
			}
		}
	}
}

func addrs(list ...string) (out []netip.Addr) {
	for _, a := range list {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

// node is one public traffic comes in through, at its addresses, that Velrod logs in to at logIn.
func node(logIn string, addresses ...string) entry {
	return entry{{Addresses: addrs(addresses...), LogIn: logIn}}
}

func TestRecords(t *testing.T) {
	for name, tc := range map[string]struct {
		entry   entry
		public  string
		private string
	}{
		"its own public address":             {node("203.0.113.7", "203.0.113.7"), "203.0.113.7", "203.0.113.7"},
		"a private one beside it":            {node("node.example.com", "10.0.0.2", "203.0.113.7"), "203.0.113.7", "10.0.0.2 203.0.113.7"},
		"a cloud's, behind a public address": {node("203.0.113.7", "10.0.0.2"), "203.0.113.7", "10.0.0.2"},
		"at home, behind a router":           {node("192.168.1.5", "192.168.1.5"), "192.168.1.5", "192.168.1.5"},
		"a carrier's":                        {node("100.64.0.9", "100.64.0.9"), "100.64.0.9", "100.64.0.9"},
		"two nodes":                          {append(node("a", "203.0.113.7"), node("b", "203.0.113.8")...), "203.0.113.7 203.0.113.8", "203.0.113.7 203.0.113.8"},
	} {
		for c, want := range map[Certificate]string{Public: tc.public, Private: tc.private} {
			var got []string
			for _, r := range tc.entry.records("shop.example.com", c) {
				if r.Type != "A" || r.Name != "shop.example.com" {
					t.Errorf("%s: %+v", name, r)
				}
				got = append(got, r.Value)
			}
			if strings.Join(got, " ") != want {
				t.Errorf("%s, %s: %v, want %s", name, c, got, want)
			}
		}
	}
}

func TestStatus(t *testing.T) {
	here := &DNS{Leads: Here}
	on := serving{cluster: "Lab", on: true, mainPort: 80, ports: []int{80, 9001}, live: true, entry: node("a", "203.0.113.7")}
	with := func(change func(*serving)) serving {
		s := on
		change(&s)
		return s
	}
	well := &State{Certified: true, Routed: true}
	for name, tc := range map[string]struct {
		domain  Domain
		serving serving
		state   *State
		want    Status
		says    string
	}{
		"ready":                           {Domain{DNS: here}, on, well, StatusReady, "Visitors reach"},
		"Velrod can't tell its DNS":       {Domain{DNS: &DNS{Leads: Unsure}}, on, well, StatusReady, "Visitors reach"},
		"no public traffic":               {Domain{DNS: here}, with(func(s *serving) { s.on = false }), well, StatusOff, "Lab takes no public traffic"},
		"just added":                      {Domain{}, on, nil, StatusPending, "putting it in the cluster"},
		"no record":                       {Domain{DNS: &DNS{Leads: Nowhere}, Certificate: Public}, on, &State{}, StatusNoDNS, "gets its certificate once it has one"},
		"no record any more":              {Domain{DNS: &DNS{Leads: Nowhere}, Certificate: Public}, on, well, StatusNoDNS, "finds no DNS record"},
		"no record, private":              {Domain{DNS: &DNS{Leads: Nowhere}, Certificate: Private}, on, well, StatusNoDNS, "finds no DNS record"},
		"leads elsewhere":                 {Domain{DNS: &DNS{Leads: Elsewhere, Message: "It leads to 198.51.100.4."}}, on, well, StatusProblem, "198.51.100.4"},
		"ready, its cluster out of reach": {Domain{DNS: here}, with(func(s *serving) { s.problem = "Velrod couldn't log in." }), well, StatusReady, "Visitors reach"},
		"waiting on one out of reach":     {Domain{DNS: here}, with(func(s *serving) { s.problem = "Velrod couldn't log in." }), &State{}, StatusProblem, "couldn't log in"},
		"getting its certificate":         {Domain{DNS: here}, on, &State{Issuing: "Let's Encrypt checks it."}, StatusPending, "Getting its certificate. Let's Encrypt checks it."},
		"asking for it":                   {Domain{DNS: here}, on, &State{}, StatusPending, "Getting its certificate."},
		"refused one":                     {Domain{DNS: here}, on, &State{Failed: true, Issuing: "too many certificates"}, StatusProblem, "too many certificates. Velrod tries again."},
		"refused by Kubernetes":           {Domain{DNS: here}, on, &State{Certified: true, Refused: "Kubernetes refused its HTTPRoute."}, StatusProblem, "refused its HTTPRoute"},
		"no live release":                 {Domain{DNS: here}, with(func(s *serving) { s.live, s.mainPort, s.ports = false, 0, nil }), &State{Certified: true}, StatusPending, "once a release of its service is live"},
		"a service with no port":          {Domain{DNS: here}, with(func(s *serving) { s.mainPort, s.ports = 0, nil }), &State{Certified: true}, StatusProblem, "listens on no port"},
		"another port":                    {Domain{DNS: here, Port: 9001}, on, well, StatusReady, "Visitors reach"},
		"a port it doesn't have":          {Domain{DNS: here, Port: 3000}, on, well, StatusProblem, "port 3000 any more"},
		"its route on its way":            {Domain{DNS: here}, on, &State{Certified: true}, StatusPending, "sending its visitors"},
		"its DNS before its cluster is":   {Domain{DNS: here}, on, nil, StatusPending, "putting it in the cluster"},
	} {
		tc.domain.Hostname = "shop.example.com"
		tc.domain.explain(tc.serving, tc.state)
		if tc.domain.Status != tc.want || !strings.Contains(tc.domain.Message, tc.says) {
			t.Errorf("%s: %s, %q", name, tc.domain.Status, tc.domain.Message)
		}
	}
	asked := Domain{DNS: here}
	if asked.explain(on, &State{}); asked.Message != "Getting its certificate." {
		t.Errorf("before anything's said of its certificate: %q", asked.Message)
	}
	d := Domain{Hostname: "web-shop.apps.example.com", Generated: true}
	if d.explain(on, nil); len(d.Records) != 1 || d.Records[0].Name != "*.apps.example.com" {
		t.Errorf("a generated name's records: %+v", d.Records)
	}
}

func TestFind(t *testing.T) {
	missing := &net.DNSError{Err: "no such host", IsNotFound: true}
	refused := errors.New("connection refused")
	public, private := node("a", "203.0.113.7"), node("192.168.1.5", "192.168.1.5")
	for name, tc := range map[string]struct {
		found []string
		err   error
		// answers are the clusters what's at each address says it is, and an address without one doesn't answer
		answers map[string]string
		entry   entry
		want    Leads
		says    string
	}{
		"to its node":                    {[]string{"203.0.113.7"}, nil, nil, public, Here, ""},
		"to the address of its cloud":    {[]string{"203.0.113.7"}, nil, nil, node("203.0.113.7", "10.0.0.2"), Here, ""},
		"no record":                      {nil, missing, nil, public, Nowhere, ""},
		"no address":                     {nil, nil, nil, public, Nowhere, ""},
		"no answer from DNS":             {nil, refused, nil, public, Unsure, "couldn't look its DNS up"},
		"through a proxy":                {[]string{"198.51.100.4", "2001:db8::4"}, nil, map[string]string{"198.51.100.4": "ours"}, public, Here, ""},
		"to another cluster":             {[]string{"198.51.100.4"}, nil, map[string]string{"198.51.100.4": "theirs"}, public, Elsewhere, "leads to 198.51.100.4, which isn't this cluster. Change its record"},
		"to someone else's server":       {[]string{"198.51.100.4", "198.51.100.5"}, nil, map[string]string{"198.51.100.4": "", "198.51.100.5": ""}, public, Elsewhere, "Change its records"},
		"to nothing that answers":        {[]string{"198.51.100.4"}, nil, nil, public, Elsewhere, "isn't this cluster"},
		"to its node and elsewhere":      {[]string{"203.0.113.7", "198.51.100.4"}, nil, map[string]string{"198.51.100.4": ""}, public, Elsewhere, "leads to 198.51.100.4 too, which isn't this cluster, so some visitors"},
		"an IPv6 address of its node":    {[]string{"203.0.113.7", "2001:db8::4"}, nil, nil, public, Elsewhere, "2001:db8::4 too"},
		"through a router that answers":  {[]string{"203.0.113.9"}, nil, map[string]string{"203.0.113.9": "ours"}, private, Here, ""},
		"through a router that's silent": {[]string{"203.0.113.9"}, nil, nil, private, Unsure, "fine if a router there"},
		"a router's own page":            {[]string{"203.0.113.9"}, nil, map[string]string{"203.0.113.9": ""}, private, Elsewhere, "isn't this cluster"},
	} {
		c := &checker{now: time.Now,
			lookup: func(context.Context, string) ([]netip.Addr, error) { return addrs(tc.found...), tc.err },
			probe: func(_ context.Context, _ string, at netip.Addr) (string, error) {
				if got, ok := tc.answers[at.String()]; ok {
					return got, nil
				}
				return "", refused
			}}
		d := c.check(t.Context(), "shop.example.com", "ours", tc.entry)
		if d.Leads != tc.want || !strings.Contains(d.Message, tc.says) || tc.says == "" && d.Message != "" || d.CheckedAt == nil {
			t.Errorf("%s: %s, %q", name, d.Leads, d.Message)
		}
	}
}

func TestProbeAsksNothingOfItself(t *testing.T) {
	for _, a := range addrs("127.0.0.1", "0.0.0.0", "169.254.169.254", "::1") {
		if got, err := probe(t.Context(), "shop.example.com", a); got != "" || err != nil {
			t.Errorf("%s: %q, %v", a, got, err)
		}
	}
}

func TestWhyNoCertificate(t *testing.T) {
	for in, want := range map[string]string{
		`The certificate request has failed to complete and will be retried: Failed to wait for order resource "a-1" to become ready: order is in "errored" state: Failed to create Order: 429 urn:ietf:params:acme:error:rateLimited: too many certificates`: "Failed to create Order: 429 urn:ietf:params:acme:error:rateLimited: too many certificates",
		"The certificate request has failed to complete and will be retried: denied": "denied",
		"something new": "something new",
	} {
		if got := issuanceFailed(in); got != want {
			t.Errorf("%q", got)
		}
	}
	for in, want := range map[string]string{
		`Waiting for HTTP-01 challenge propagation: failed to perform self check GET request 'http://a.test/x': Get "http://a.test/x": dial tcp: lookup a.test on 10.96.0.10:53: no such host`: "doesn't find its DNS record yet",
		`Waiting for HTTP-01 challenge propagation: failed to perform self check GET request 'http://a.test/x': dial tcp 192.168.122.94:80: connect: no route to host`:                         "don't get to the cluster yet",
		`Waiting for HTTP-01 challenge propagation: wrong status code '404', expected '200'`:                                                                                                   "don't get the answer to Let's Encrypt's check yet",
		"": "Let's Encrypt checks",
	} {
		if got := challengeWaits(in); !strings.Contains(got, want) {
			t.Errorf("%q for %q", got, in)
		}
	}
}

// dnsServer answers each question as answer fills the message in, and returns its address.
func dnsServer(t *testing.T, answer func(q dnsmessage.Question, m *dnsmessage.Message)) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		in := make([]byte, 1500)
		for {
			n, from, err := conn.ReadFrom(in)
			if err != nil {
				return
			}
			var asked dnsmessage.Message
			if asked.Unpack(in[:n]) != nil {
				continue
			}
			m := dnsmessage.Message{Header: dnsmessage.Header{ID: asked.ID, Response: true, Authoritative: true}, Questions: asked.Questions}
			answer(asked.Questions[0], &m)
			if out, err := m.Pack(); err == nil {
				_, _ = conn.WriteTo(out, from)
			}
		}
	}()
	return conn.LocalAddr().String()
}

// What one of a zone's servers says counts only when it's all there is to know of a name
func TestAskServer(t *testing.T) {
	name := func(s string) dnsmessage.Name { return dnsmessage.MustNewName(s) }
	record := func(q dnsmessage.Question, b dnsmessage.ResourceBody) dnsmessage.Resource {
		return dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 60}, Body: b}
	}
	for what, tc := range map[string]struct {
		answer func(q dnsmessage.Question, m *dnsmessage.Message)
		found  []string
		sure   bool
	}{
		"its addresses": {func(q dnsmessage.Question, m *dnsmessage.Message) {
			if q.Type == dnsmessage.TypeA {
				m.Answers = append(m.Answers, record(q, &dnsmessage.AResource{A: [4]byte{203, 0, 113, 7}}))
			} else {
				m.Answers = append(m.Answers, record(q, &dnsmessage.AAAAResource{AAAA: netip.MustParseAddr("2001:db8::7").As16()}))
			}
		}, []string{"203.0.113.7", "2001:db8::7"}, true},
		"no such name": {func(_ dnsmessage.Question, m *dnsmessage.Message) { m.RCode = dnsmessage.RCodeNameError }, nil, true},
		"no address":   {func(dnsmessage.Question, *dnsmessage.Message) {}, nil, true},
		"a zone below, with servers of its own": {func(_ dnsmessage.Question, m *dnsmessage.Message) {
			m.Authoritative = false
			m.Authorities = append(m.Authorities, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: name("sub.example.com."), Class: dnsmessage.ClassINET}, Body: &dnsmessage.NSResource{NS: name("ns.sub.example.com.")}})
			m.Additionals = append(m.Additionals, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: name("ns.sub.example.com."), Class: dnsmessage.ClassINET}, Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 53}}})
		}, nil, false},
		"another's name": {func(q dnsmessage.Question, m *dnsmessage.Message) {
			m.Answers = append(m.Answers, record(q, &dnsmessage.CNAMEResource{CNAME: name("shop.hosting.example.")}))
		}, nil, false},
		"trouble": {func(_ dnsmessage.Question, m *dnsmessage.Message) { m.RCode = dnsmessage.RCodeServerFailure }, nil, false},
	} {
		found, sure := askServer(t.Context(), dnsServer(t, tc.answer), "shop.sub.example.com")
		if sure != tc.sure || !slices.Equal(found, addrs(tc.found...)) {
			t.Errorf("%s: %v, sure %v", what, found, sure)
		}
	}
	if found, sure := askServer(t.Context(), "127.0.0.1:1", "shop.example.com"); sure || len(found) > 0 {
		t.Errorf("a server that isn't there was sure: %v", found)
	}
}

// Addresses that don't answer each take a while, and all of them no longer than one
func TestAsksAddressesSideBySide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		found := addrs("198.51.100.1", "198.51.100.2", "198.51.100.3", "198.51.100.4", "198.51.100.5")
		c := &checker{now: time.Now, lookup: func(context.Context, string) ([]netip.Addr, error) { return slices.Clone(found), nil },
			probe: func(context.Context, string, netip.Addr) (string, error) {
				time.Sleep(probeTimeout)
				return "", errors.New("no answer")
			}}
		began := time.Now()
		if d := c.check(t.Context(), "shop.example.com", "ours", node("a", "203.0.113.7")); d.Leads != Elsewhere || time.Since(began) > probeTimeout {
			t.Errorf("%s after %s", d.Leads, time.Since(began))
		}
	})
}
