package domains

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/publicsuffix"

	"github.com/velrod-dev/velrod/apps/server/internal/prose"
)

// Leads is where a name's DNS records lead.
type Leads string

const (
	// Here is to the cluster, itself or through a proxy or a router
	Here Leads = "here"
	// Nowhere is to nothing, with no record, and Elsewhere to something that isn't the cluster
	Nowhere   Leads = "nowhere"
	Elsewhere Leads = "elsewhere"
	// Unsure is what Velrod's own server can't tell, though visitors and Let's Encrypt may
	Unsure Leads = "unsure"
)

// DNS is what Velrod found as it looked a name up.
type DNS struct {
	Leads Leads `json:"leads"`
	// Addresses are those its records have
	Addresses []netip.Addr `json:"addresses,omitempty"`
	// Message says what's wrong with them, and what to do, or why Velrod can't tell
	Message string `json:"message,omitempty"`
	// Cluster is the cluster's own addresses then, which Leads goes by: with others now, it says nothing
	Cluster []netip.Addr `json:"cluster,omitempty"`
	// CheckedAt is when, nil once someone asks for it again
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

const (
	// lookupTimeout bounds looking a name up, and serverTimeout asking one of its zone's servers
	lookupTimeout = 10 * time.Second
	serverTimeout = 3 * time.Second
	// probeTimeout bounds asking what's at an address who it is
	probeTimeout = 4 * time.Second
)

// clusterHeader is on the redirect every domain has, with the cluster's ID: what tells that a request got to it.
const clusterHeader = "velrod-cluster"

// checker finds where names lead.
type checker struct {
	lookup func(ctx context.Context, name string) ([]netip.Addr, error)
	// probe asks what answers for the name on port 80 at the address which cluster it is, empty for none of Velrod's
	probe func(ctx context.Context, name string, at netip.Addr) (cluster string, err error)
	now   func() time.Time
}

func newChecker() *checker { return &checker{lookup: lookup, probe: probe, now: time.Now} }

// check finds whether name leads to the cluster, whose public traffic comes in at e.
func (c *checker) check(ctx context.Context, name, cluster string, e entry) *DNS {
	at := c.now().UTC()
	d := c.find(ctx, name, cluster, e)
	d.Cluster, d.CheckedAt = e.addresses(), &at
	return d
}

func (c *checker) find(ctx context.Context, name, cluster string, e entry) *DNS {
	within, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	found, err := c.lookup(within, name)
	if notFound(err) || err == nil && len(found) == 0 {
		return &DNS{Leads: Nowhere}
	}
	if err != nil {
		return &DNS{Leads: Unsure, Message: "Velrod couldn't look its DNS up: " + prose.Sentence(err)}
	}
	slices.SortFunc(found, netip.Addr.Compare)
	d := &DNS{Leads: Here, Addresses: slices.Compact(found)}
	ours := e.addresses()
	rest := slices.DeleteFunc(slices.Clone(d.Addresses), func(a netip.Addr) bool { return slices.Contains(ours, a) })
	if len(rest) == 0 {
		return d
	}
	// Others can be a proxy's or a router's, which sends visitors on to the cluster. They're asked side by side, as those that
	// don't answer each take a while
	type answer struct {
		cluster string
		err     error
	}
	answers := make([]answer, len(rest))
	var wg sync.WaitGroup
	for i, a := range rest {
		wg.Go(func() { answers[i].cluster, answers[i].err = c.probe(ctx, name, a) })
	}
	wg.Wait()
	var wrong, silent []string
	through := false
	for i, a := range rest {
		switch got := answers[i]; {
		case got.err != nil:
			silent = append(silent, a.String())
		case got.cluster == cluster:
			through = true
		default:
			wrong = append(wrong, a.String())
		}
	}
	switch {
	case len(wrong) == 0 && (len(silent) == 0 || through):
		// Velrod's own server may have no IPv6 to reach a proxy's other addresses by
		return d
	case len(wrong) == 0 && e.private() && len(silent) == len(d.Addresses):
		// A router's own address often can't be reached from the network behind it, where Velrod's server may be too
		d.Leads = Unsure
		d.Message = fmt.Sprintf("Nothing answers Velrod at %s, where its DNS leads. That's fine if a router there sends ports 80 and 443 on to the cluster.", prose.JoinAnd(silent))
		return d
	}
	bad := slices.Concat(wrong, silent)
	d.Leads = Elsewhere
	d.Message = fmt.Sprintf("Its DNS leads to %s, which isn't this cluster. Change its %s to lead here.", prose.JoinAnd(bad), prose.Agree(len(bad), "record", "records"))
	if len(bad) < len(d.Addresses) {
		d.Message = fmt.Sprintf("Its DNS leads to %s too, which %s this cluster, so some visitors don't get here. Remove the %s.", prose.JoinAnd(bad),
			prose.Agree(len(bad), "isn't", "aren't"), prose.Agree(len(bad), "record", "records"))
	}
	return d
}

func notFound(err error) bool {
	e, ok := errors.AsType[*net.DNSError](err)
	return ok && e.IsNotFound
}

// lookup finds a name's addresses. It asks the servers of the name's own zone first: others remember for a while that a
// name had no record, which someone is about to add, and would keep Velrod and the cluster from seeing it.
func lookup(ctx context.Context, name string) ([]netip.Addr, error) {
	if zone, err := publicsuffix.EffectiveTLDPlusOne(name); err == nil {
		servers, _ := net.DefaultResolver.LookupNS(ctx, zone+".")
		for _, server := range servers[:min(len(servers), 2)] {
			if found, sure := askServer(ctx, net.JoinHostPort(server.Host, "53"), name); sure {
				return found, nil
			}
		}
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", name+".")
}

// askServer asks one of a zone's servers, at its address, for the name's addresses, and reports whether what it says is all
// there is to know. It isn't of a name that's another's, nor of one in a zone below that has servers of its own: it only
// refers to those, which Go's resolver takes for there being no such name.
func askServer(ctx context.Context, at, name string) (found []netip.Addr, sure bool) {
	ctx, cancel := context.WithTimeout(ctx, serverTimeout)
	defer cancel()
	asked, err := dnsmessage.NewName(name + ".")
	if err != nil {
		return nil, false
	}
	alias := false
	for _, kind := range []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA} {
		said, err := ask(ctx, at, dnsmessage.Question{Name: asked, Type: kind, Class: dnsmessage.ClassINET})
		if err != nil || !said.Authoritative || said.Truncated || said.RCode != dnsmessage.RCodeSuccess && said.RCode != dnsmessage.RCodeNameError {
			return nil, false
		}
		for _, a := range said.Answers {
			switch b := a.Body.(type) {
			case *dnsmessage.AResource:
				found = append(found, netip.AddrFrom4(b.A))
			case *dnsmessage.AAAAResource:
				found = append(found, netip.AddrFrom16(b.AAAA))
			case *dnsmessage.CNAMEResource:
				alias = true
			}
		}
	}
	return found, len(found) > 0 || !alias
}

// ask sends the question to a DNS server, and returns its answer.
func ask(ctx context.Context, at string, q dnsmessage.Question) (dnsmessage.Message, error) {
	id := uint16(rand.Uint32())
	out, err := (&dnsmessage.Message{Header: dnsmessage.Header{ID: id}, Questions: []dnsmessage.Question{q}}).Pack()
	if err != nil {
		return dnsmessage.Message{}, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "udp", at)
	if err != nil {
		return dnsmessage.Message{}, err
	}
	defer conn.Close()
	if by, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(by)
	}
	if _, err := conn.Write(out); err != nil {
		return dnsmessage.Message{}, err
	}
	in := make([]byte, 1232)
	for {
		n, err := conn.Read(in)
		if err != nil {
			return dnsmessage.Message{}, err
		}
		var said dnsmessage.Message
		if said.Unpack(in[:n]) == nil && said.Response && said.ID == id {
			return said, nil
		}
	}
}

// probe requests the name on port 80 at the address, and returns the cluster the answer says it's from. One that would be
// Velrod's own server is no cluster's.
func probe(ctx context.Context, name string, at netip.Addr) (string, error) {
	if at.IsLoopback() || at.IsUnspecified() || at.IsLinkLocalUnicast() {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+name+"/", nil)
	if err != nil {
		return "", err
	}
	// Straight there, not through a proxy Velrod's server may be behind, and no further than its redirect
	t := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, netip.AddrPortFrom(at, 80).String())
	}}
	res, err := t.RoundTrip(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	return res.Header.Get(clusterHeader), nil
}
