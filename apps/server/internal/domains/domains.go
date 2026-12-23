// Package domains gives services names visitors reach them at, through public traffic: any of one's own, or one generated
// under the cluster's base domain. Each has a certificate, a listener for it, a redirect from HTTP and a route to its
// service, which the Keeper keeps in the cluster, along with what it reads of them and of the name's DNS.
package domains

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/idna"

	"github.com/velrod-dev/velrod/apps/server/internal/actor"
	"github.com/velrod-dev/velrod/apps/server/internal/gateway"
	"github.com/velrod-dev/velrod/apps/server/internal/prose"
	"github.com/velrod-dev/velrod/apps/server/internal/validation"
)

// Certificate is whose certificate a domain has.
type Certificate string

const (
	// Public is Let's Encrypt's, for names the internet reaches, and Private the cluster's own authority's, for names only
	// a network of one's own does
	Public  Certificate = "public"
	Private Certificate = "private"
)

// issuers are who gives each, in cert-manager.
var issuers = map[Certificate]string{Public: gateway.PublicIssuer, Private: gateway.PrivateIssuer}

// Domain is a name visitors reach a service at.
type Domain struct {
	ID        uuid.UUID
	ServiceID uuid.UUID
	Hostname  string
	// Generated is whether it's under the cluster's base domain, and moves with it
	Generated bool
	// Port is the service's port it leads to, 0 for its first, whichever that is
	Port        int
	Certificate Certificate
	CreatedBy   actor.Actor
	CreatedAt   time.Time
	Status      Status
	// Message says what Status means for it, and what to do, in a sentence or two
	Message string
	// Records are what its DNS needs for visitors to get to the cluster
	Records []Record
	// DNS is where it led when Velrod last looked, nil before that
	DNS *DNS
	// ExpiresAt is when its certificate does, nil while it has none. cert-manager renews it well before
	ExpiresAt *time.Time
}

// Status is how a domain is.
type Status string

const (
	// StatusOff is one on a cluster that takes no public traffic
	StatusOff Status = "off"
	// StatusNoDNS is one with no DNS record yet
	StatusNoDNS Status = "no_dns"
	// StatusPending is one on its way, with nothing for anyone to do
	StatusPending Status = "pending"
	// StatusProblem is one that something keeps from working
	StatusProblem Status = "problem"
	StatusReady   Status = "ready"
)

// Record is a DNS record.
type Record struct{ Type, Name, Value string }

// State is how a domain is in its cluster, as Velrod last read it.
type State struct {
	// Certified is whether it has a certificate, that lasts until ExpiresAt, and Issuing why it doesn't yet. Failed is
	// whether getting one failed, which cert-manager tries again
	Certified bool       `json:"certified"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Issuing   string     `json:"issuing,omitempty"`
	Failed    bool       `json:"failed,omitempty"`
	// Routed is whether requests for it get to its service, and Refused why the cluster doesn't take what's to do that
	Routed  bool   `json:"routed"`
	Refused string `json:"refused,omitempty"`
}

// serving is what bears on a domain beyond itself.
type serving struct {
	cluster string
	// on is whether its cluster takes public traffic, and problem why Velrod couldn't bring it in step with its domains
	on      bool
	problem string
	// mainPort is the first port of the release that answers, 0 with none, and ports are those of the live release
	mainPort int
	ports    []int
	live     bool
	entry    entry
}

// explain sets the domain's Status, Message and Records, from what Velrod last read of it.
func (d *Domain) explain(s serving, st *State) {
	d.Records = s.entry.records(d.recordName(), d.Certificate)
	if st != nil {
		d.ExpiresAt = st.ExpiresAt
	}
	d.Status, d.Message = d.status(s, st)
	// One that's ready stays so while Velrod can't get to its cluster, as visitors may all the same
	if d.Status == StatusPending && s.problem != "" {
		d.Status, d.Message = StatusProblem, s.problem
	}
}

// recordName is the name its DNS records have: its own, or for one generated, the wildcard its base domain needs.
func (d *Domain) recordName() string {
	if _, base, ok := strings.Cut(d.Hostname, "."); ok && d.Generated {
		return "*." + base
	}
	return d.Hostname
}

func (d *Domain) status(s serving, st *State) (Status, string) {
	switch {
	case !s.on:
		return StatusOff, fmt.Sprintf("%s takes no public traffic, so nobody reaches it.", s.cluster)
	case d.DNS != nil && d.DNS.Leads == Nowhere && d.Certificate == Public && (st == nil || !st.Certified):
		return StatusNoDNS, "It has no DNS record yet. Velrod gets its certificate once it does."
	case d.DNS != nil && d.DNS.Leads == Nowhere:
		return StatusNoDNS, "Velrod finds no DNS record for it, and visitors reach it only once theirs does."
	case d.DNS != nil && d.DNS.Leads == Elsewhere:
		return StatusProblem, d.DNS.Message
	case s.live && len(s.ports) == 0:
		return StatusProblem, "Its service listens on no port, so there's nothing to send visitors to. Give it one in its settings, then deploy."
	case s.live && d.Port != 0 && !slices.Contains(s.ports, d.Port):
		return StatusProblem, fmt.Sprintf("Its service doesn't listen on port %d any more. Pick one it does.", d.Port)
	case st == nil || d.DNS == nil:
		return StatusPending, "Velrod is putting it in the cluster."
	case st.Refused != "":
		return StatusProblem, st.Refused
	case st.Failed:
		return StatusProblem, "It has no certificate: " + prose.EndSentence(st.Issuing) + " Velrod tries again."
	case !st.Certified:
		return StatusPending, prose.EndSentence("Getting its certificate. " + st.Issuing)
	case s.mainPort == 0 && d.Port == 0 || !s.live:
		return StatusPending, "It leads to its service once a release of that is live."
	case !st.Routed:
		return StatusPending, "Velrod is sending its visitors to the service."
	}
	return StatusReady, "Visitors reach the service at it."
}

// entry is where a cluster's public traffic comes in, by node: its own addresses, and the one Velrod logs in to it at.
type entry []struct {
	Addresses []netip.Addr
	LogIn     string
}

// addresses are all a name could lead to.
func (e entry) addresses() []netip.Addr {
	var all []netip.Addr
	for _, n := range e {
		all = append(all, n.Addresses...)
		if a, ok := publicAddress(n.LogIn); ok && !slices.Contains(all, a) {
			all = append(all, a)
		}
	}
	return all
}

// records are the DNS records that lead name to the cluster. For a public certificate, a node's are those the internet
// reaches: its own, or else the one Velrod logs in to it at, as a cloud's server has a private address and the cloud sends
// it what comes to a public one. One with neither has its private ones, which a router can send visitors to.
func (e entry) records(name string, c Certificate) []Record {
	var out []Record
	for _, n := range e {
		list := n.Addresses
		if c == Public {
			public := slices.DeleteFunc(slices.Clone(n.Addresses), func(a netip.Addr) bool { return !isPublic(a) })
			if a, ok := publicAddress(n.LogIn); ok && len(public) == 0 {
				public = []netip.Addr{a}
			}
			if len(public) > 0 {
				list = public
			}
		}
		for _, a := range list {
			out = append(out, Record{Type: "A", Name: name, Value: a.String()})
		}
	}
	return out
}

func publicAddress(s string) (netip.Addr, bool) {
	a, err := netip.ParseAddr(s)
	return a, err == nil && a.Is4() && isPublic(a)
}

// carriers is the range of the addresses carriers give customers who share a public one.
var carriers = netip.MustParsePrefix("100.64.0.0/10")

func isPublic(a netip.Addr) bool {
	return a.IsGlobalUnicast() && !a.IsPrivate() && !carriers.Contains(a)
}

// toASCII is names as DNS has them, those in other scripts in Punycode.
var toASCII = idna.New(idna.MapForLookup(), idna.Transitional(false), idna.StrictDomainName(true))

// canonical is a domain as DNS has it, such as shop.example.com, and whether it's one someone could have: two labels or
// more, and no address.
func canonical(s string) (string, bool) {
	name, err := toASCII.ToASCII(strings.TrimSuffix(strings.TrimSpace(s), "."))
	if err != nil {
		return "", false
	}
	host, ok := validation.CanonicalHost(name)
	_, notIP := netip.ParseAddr(host)
	return host, ok && notIP != nil && strings.Contains(host, ".")
}

const notADomain = "must be a domain, such as shop.example.com, without https:// or a path"

func checkCertificate(c Certificate, errs *validation.Errors) {
	if issuers[c] == "" {
		errs.Add("certificate", "must be public or private")
	}
}

// maxLabel is the longest label DNS takes
const maxLabel = 63

// labelFor is the first label of a service's generated name: its hostname, then its project's namespace without the
// environment's name, as web-shop for web in shop-production. Cut short, or another's already, it ends in the last digits
// of the service's ID.
func labelFor(hostname, namespace, environment string, id uuid.UUID, taken bool) string {
	label := hostname + "-" + strings.TrimSuffix(namespace, "-"+environment)
	if len(label) <= maxLabel && !taken {
		return label
	}
	suffix := "-" + id.String()[28:]
	return strings.TrimRight(label[:min(len(label), maxLabel-len(suffix))], "-") + suffix
}
