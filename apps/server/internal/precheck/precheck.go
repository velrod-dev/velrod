// Package precheck checks a cluster's nodes over SSH before setup, for everything that would make
// setting them up with kubeadm fail: access, the system, its resources, conflicts and the network.
// The checks only read. What they find to fix is fixed only in a run a person asked for, with the fixes they picked.
package precheck

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/velrod-dev/velrod/apps/server/internal/clusters"
	"github.com/velrod-dev/velrod/apps/server/internal/jobs"
	"github.com/velrod-dev/velrod/apps/server/internal/nodes"
	"github.com/velrod-dev/velrod/apps/server/internal/remote"
	"github.com/velrod-dev/velrod/apps/server/internal/runlog"
)

//go:embed probe.sh
var probeScript string

// nodeTimeout bounds all the checks of one node
const nodeTimeout = 2 * time.Minute

// NodeReport is the outcome of the checks on one node.
type NodeReport struct {
	NodeID uuid.UUID
	// HostKey is the SSH host key the node presented, for Velrod to recognize it by; nil if login failed
	HostKey ssh.PublicKey
	// Results stop after login or sudo when either fails, since the other checks need both
	Results []Result
}

// Level is how a log line reads: progress, or how a check came out.
type Level = runlog.Level

const (
	LevelInfo    = runlog.Info
	LevelSuccess = runlog.Success
	LevelWarning = runlog.Warning
	LevelError   = runlog.Error
)

var statusLevels = map[Status]Level{Passed: LevelSuccess, Warning: LevelWarning, Failed: LevelError}

// Logger records what the checks do as they go, for people to follow live; see runlog.Logger.
type Logger = runlog.Logger

// add appends results to the report and logs each one.
func (r *NodeReport) add(log Logger, results ...Result) {
	for _, res := range results {
		r.Results = append(r.Results, res)
		log(r.NodeID, statusLevels[res.Status], res.Title+": "+res.Message)
	}
}

// CheckNodes checks every node of c in parallel, logging in with signer, and tells log what it does.
// known holds the host keys recorded for nodes Velrod logged in to before, by node ID.
func CheckNodes(ctx context.Context, signer ssh.Signer, c clusters.Cluster, known map[uuid.UUID]ssh.PublicKey, log Logger) []NodeReport {
	if log == nil {
		log = func(uuid.UUID, Level, string) {}
	}
	reports := make([]NodeReport, len(c.Nodes))
	probed := make([]*facts, len(c.Nodes))
	// A bug on one node fails the job, rather than crash the worker
	var wg jobs.Group
	for i, n := range c.Nodes {
		wg.Go(func() {
			reports[i], probed[i] = checkNode(ctx, signer, c, n, known[n.ID], log, nil)
		})
	}
	// Checks change nothing, so a bug fails the job, which tries again
	if err := wg.Wait(); err != nil {
		panic(err)
	}
	hostKeys := make([][]string, len(c.Nodes))
	for i, f := range probed {
		if f != nil {
			hostKeys[i] = slices.Clone(f.hostKeys)
		}
		// The key it logged in with too, in case the SSH server keeps its keys somewhere else
		if f != nil && reports[i].HostKey != nil {
			hostKeys[i] = append(hostKeys[i], authorizedKey(reports[i].HostKey))
		}
	}
	for i := range reports {
		if probed[i] != nil {
			reports[i].add(log, checkIdentity(c.Nodes, probed, i), checkHostKeys(c.Nodes, hostKeys, i))
		}
	}
	return reports
}

// CheckJoiningNode checks one node joining c, a cluster that's set up, as CheckNodes checks the nodes of one that
// isn't, and returns its report alone. It also reads the cluster's other nodes, changing nothing, to tell whether the
// new one is a clone of any of them; one it can't read is left out of the comparison, which the results say. From the
// control plane it reads the API server the node joins through, which the node must reach, and the cluster's Nodes,
// none of which may have its name. None when the node is no longer in c, or isn't one of its workers, the only nodes
// that join.
func CheckJoiningNode(ctx context.Context, signer ssh.Signer, c clusters.Cluster, nodeID uuid.UUID, known map[uuid.UUID]ssh.PublicKey,
	log Logger) []NodeReport {
	if log == nil {
		log = func(uuid.UUID, Level, string) {}
	}
	i := slices.IndexFunc(c.Nodes, func(n nodes.Node) bool { return n.ID == nodeID })
	cp := slices.IndexFunc(c.Nodes, func(n nodes.Node) bool { return n.Role == nodes.RoleControlPlane })
	if i == -1 || cp == -1 || cp == i {
		return nil
	}
	var report NodeReport
	peers := make([]peer, len(c.Nodes))
	cpRead := make(chan struct{})
	// Once its own checks are done, the node waits for the control plane's read, which runs alongside them
	join := func(ctx context.Context, client runner) []Result {
		<-cpRead
		if peers[cp].cluster == nil {
			return unreadCluster(c.Nodes[cp], c.Nodes[i].Name, peers[cp].unread)
		}
		view := peers[cp].cluster
		log(nodeID, LevelInfo, fmt.Sprintf("Connecting to the API server, at %s.", view.endpoint))
		unreachable, err := reach(ctx, client, view.endpoint)
		return []Result{checkAPIServer(view.endpoint, unreachable, err), checkNodeName(*view, c.Nodes[i].Name)}
	}
	// A bug on one node fails the job, rather than crash the worker
	var wg jobs.Group
	for j, n := range c.Nodes {
		wg.Go(func() {
			switch j {
			case i:
				var f *facts
				report, f = checkNode(ctx, signer, c, n, known[n.ID], log, join)
				peers[j] = peer{facts: f, hostKey: report.HostKey}
			case cp:
				defer close(cpRead)
				peers[j] = peerOf(ctx, signer, n, known[n.ID], log)
			default:
				peers[j] = peerOf(ctx, signer, n, known[n.ID], log)
			}
		})
	}
	// Checks change nothing, so a bug fails the job, which tries again
	if err := wg.Wait(); err != nil {
		panic(err)
	}
	if peers[i].facts == nil {
		return []NodeReport{report}
	}
	var unread []string
	probed := make([]*facts, len(c.Nodes))
	hostKeys := make([][]string, len(c.Nodes))
	for j, p := range peers {
		if p.facts == nil {
			unread = append(unread, c.Nodes[j].Name)
			continue
		}
		probed[j] = p.facts
		hostKeys[j] = append(slices.Clone(p.facts.hostKeys), authorizedKey(p.hostKey))
	}
	identity, keys := checkIdentity(c.Nodes, probed, i), checkHostKeys(c.Nodes, hostKeys, i)
	if len(unread) > 0 {
		note := fmt.Sprintf(" Velrod couldn't read %s, so this server isn't compared with it.", joinAnd(unread))
		if len(unread) > 1 {
			note = fmt.Sprintf(" Velrod couldn't read %s, so this server isn't compared with them.", joinAnd(unread))
		}
		identity.Message += note
		keys.Message += note
	}
	report.add(log, identity, keys)
	return []NodeReport{report}
}

// peer is what Velrod read of a node of the cluster another node joins, changing nothing.
type peer struct {
	// facts tell the node apart from the joining one; nil when Velrod couldn't read them
	facts   *facts
	hostKey ssh.PublicKey
	// cluster is what a control plane says of the cluster: nil on a worker, and on a control plane Velrod couldn't
	// read, with unread saying why
	cluster *clusterView
	unread  string
}

// peerOf reads node n of a cluster another node joins, logging in as the checks do and changing nothing: what tells
// it apart from the joining node, and the cluster as a control plane sees it. What it can't read is left out, with a
// line in the log.
func peerOf(ctx context.Context, signer ssh.Signer, n nodes.Node, known ssh.PublicKey, log Logger) peer {
	ctx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	var p peer
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}
	unread := func(why string) peer {
		log(n.ID, LevelWarning, fmt.Sprintf("Couldn't read %s to compare the new node with it: %s", n.Name, why))
		p.unread = why
		return p
	}
	log(n.ID, LevelInfo, fmt.Sprintf("Reading %s, to tell whether the new node is a clone of it.", n.Name))
	client, err := remote.Dial(ctx, target, signer, known)
	if err != nil {
		return unread(LoginProblem(target, err))
	}
	defer client.Close()
	root, sudo := checkSudo(ctx, client, target.User)
	if sudo.Status == Failed {
		return unread(sudo.Message)
	}
	if n.Role == nodes.RoleControlPlane {
		log(n.ID, LevelInfo, fmt.Sprintf("Reading the API server's address and the cluster's nodes from %s.", n.Name))
		if view, err := readCluster(ctx, client, root); err != nil {
			p.unread = endSentence(err.Error())
			log(n.ID, LevelWarning, fmt.Sprintf("Couldn't read the cluster from %s: %s", n.Name, p.unread))
		} else {
			p.cluster = &view
		}
	}
	// Without the hosts setup downloads from, the script skips reaching them, which only the new node needs
	f, err := probe(ctx, client, root, nil)
	if err != nil {
		log(n.ID, LevelWarning, fmt.Sprintf("Couldn't read %s to compare the new node with it: %s", n.Name, sentence(err)))
		return p
	}
	p.facts, p.hostKey = &f, client.HostKey
	return p
}

// probe runs probe.sh on the node as root, asking it to reach hosts, and reads what it found.
func probe(ctx context.Context, client runner, root bool, hosts []string) (facts, error) {
	cmd := "bash -s -- " + shellQuote(kernelOptionsPattern())
	for _, h := range hosts {
		cmd += " " + shellQuote(h)
	}
	if !root {
		cmd = "sudo -n " + cmd
	}
	out, err := client.Run(ctx, cmd, strings.NewReader(probeScript))
	if err == nil && out.ExitCode != 0 {
		err = fmt.Errorf("the script exited with status %d: %s", out.ExitCode, strings.TrimSpace(string(out.Stderr)))
	}
	if err != nil {
		return facts{}, err
	}
	return parseFacts(out.Stdout), nil
}

// sentence makes an error read as a sentence: capitalized, ending in a full stop.
func sentence(err error) string {
	s := err.Error()
	if s == "" {
		return s
	}
	return endSentence(strings.ToUpper(s[:1]) + s[1:])
}

// endSentence ends s with a full stop, unless it ends a sentence already.
func endSentence(s string) string {
	if s == "" || strings.ContainsAny(s[len(s)-1:], ".?!") {
		return s
	}
	return s + "."
}

// authorizedKey is key as its type and base64, the way an authorized_keys line or a .pub file starts.
func authorizedKey(key ssh.PublicKey) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

// checkNode checks node n of c, and returns its report and facts, nil if it couldn't read them. join, when given, adds
// the checks of a node joining a cluster that's set up, which run on the node once the rest are done.
func checkNode(ctx context.Context, signer ssh.Signer, c clusters.Cluster, n nodes.Node, known ssh.PublicKey, log Logger,
	join func(ctx context.Context, client runner) []Result) (NodeReport, *facts) {
	ctx, cancel := context.WithTimeout(ctx, nodeTimeout)
	defer cancel()
	report := NodeReport{NodeID: n.ID}
	target := remote.Target{Address: n.Address, Port: n.SSHPort, User: n.SSHUser}

	log(n.ID, LevelInfo, fmt.Sprintf("Connecting to %s on port %d as %s.", target.Address, target.Port, target.User))
	client, err := remote.Dial(ctx, target, signer, known)
	if err != nil {
		report.add(log, loginFailed(target, err))
		return report, nil
	}
	defer client.Close()
	report.HostKey = client.HostKey
	report.add(log, result("login", "SSH login", Passed,
		"Logged in as %s. The server's host key is %s.", target.User, ssh.FingerprintSHA256(client.HostKey)))

	root, sudo := checkSudo(ctx, client, target.User)
	report.add(log, sudo)
	if sudo.Status == Failed {
		return report, nil
	}

	var hosts []string
	for _, d := range downloads(c) {
		hosts = append(hosts, d.host)
	}
	log(n.ID, LevelInfo, "Reading the server's details.")
	started := time.Now()
	f, err := probe(ctx, client, root, hosts)
	if err != nil {
		report.add(log, result("probe", "Server details", Failed, "Couldn't read the server's details: %v.", err))
		return report, nil
	}
	// The script reads the clock first, so the time it took to run barely counts
	offset := time.Unix(f.now, 0).Sub(started.Truncate(time.Second))
	report.add(log, evaluate(c, n, f, offset)...)
	if join != nil {
		report.add(log, join(ctx, client)...)
	}
	return report, &f
}

func loginFailed(t remote.Target, err error) Result {
	const id, title = "login", "SSH login"
	where := fmt.Sprintf("%s on port %d", t.Address, t.Port)
	if hostKeyErr, ok := errors.AsType[*remote.HostKeyError](err); ok {
		return result(id, title, Failed, "The server's SSH host key has changed: it was %s, and now it's %s. That's expected if the server was reinstalled; "+
			"otherwise someone may be intercepting the connection, so Velrod didn't log in.",
			ssh.FingerprintSHA256(hostKeyErr.Want), ssh.FingerprintSHA256(hostKeyErr.Got))
	}
	if errors.Is(err, remote.ErrAuth) {
		return result(id, title, Failed, "The server refused Velrod's key for %s. Run the authorize command on the server as %s, then check again.", t.User, t.User)
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok && dnsErr.IsNotFound {
		return result(id, title, Failed, "Couldn't find %s: no such host. Check the node's address.", t.Address)
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return result(id, title, Failed, "%s refused the connection. Check the address and SSH port, and that the SSH server is running.", where)
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return result(id, title, Failed, "%s closed the connection before Velrod could log in. Check that the SSH server is running, and that nothing between Velrod and it cuts connections.", where)
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() || errors.Is(err, context.DeadlineExceeded) {
		return result(id, title, Failed, "%s didn't answer in time. Check the address, and that firewalls let Velrod reach the SSH port.", where)
	}
	// remote's errors start by naming the login, which this sentence does already
	return result(id, title, Failed, "Couldn't log in to %s: %s.", where, strings.TrimPrefix(err.Error(), "log in to "+t.String()+": "))
}

// LoginProblem says, in a sentence, why logging in to t failed, and what to do about it.
func LoginProblem(t remote.Target, err error) string {
	return loginFailed(t, err).Message
}

// runner runs commands on a node; a *remote.Client does it over SSH.
type runner interface {
	Run(ctx context.Context, cmd string, stdin io.Reader) (remote.Output, error)
}

// checkSudo reports whether the login user is root, and whether setup can run as root at all.
func checkSudo(ctx context.Context, client runner, user string) (bool, Result) {
	const id, title = "sudo", "Root access"
	out, err := client.Run(ctx, "sh -c "+shellQuote(`if [ "$(id -u)" = 0 ]; then echo root; `+
		`elif ! command -v sudo >/dev/null 2>&1; then echo no-sudo; `+
		`elif sudo -n true 2>/dev/null; then echo sudo; else echo password; fi`), nil)
	if err != nil {
		return false, result(id, title, Failed, "Couldn't check whether %s can run commands as root: %v.", user, err)
	}
	switch strings.TrimSpace(string(out.Stdout)) {
	case "root":
		return true, result(id, title, Passed, "Logged in as root.")
	case "sudo":
		return false, result(id, title, Passed, "%s can run commands as root with sudo, without a password.", user)
	case "no-sudo":
		return false, result(id, title, Failed, "%s isn't root, and sudo isn't installed. Setup runs as root, so install sudo and give %s passwordless sudo, or log in as root.", user, user)
	}
	return false, result(id, title, Failed, "%s can't use sudo without a password. Setup runs as root, so give %s passwordless sudo, such as with the line "+
		"\"%s ALL=(ALL) NOPASSWD: ALL\" in a file under /etc/sudoers.d, or log in as root.", user, user, user)
}

// Regenerating a clone's machine ID: setup reuses a copy in /run or D-Bus if one is left, so all go (systemd-machine-id-setup(8))
const machineIDFix = "Give one of them a new one with sudo rm -f /etc/machine-id /run/machine-id /var/lib/dbus/machine-id && " +
	"sudo systemd-machine-id-setup && sudo ln -sf /etc/machine-id /var/lib/dbus/machine-id, then reboot it."

// checkIdentity compares node i's identity with every other node's that was probed. kubeadm needs the product UUID
// and MAC addresses to differ; a shared machine ID or host name only warns.
func checkIdentity(list []nodes.Node, probed []*facts, i int) Result {
	const id, title = "identity", "Unique identity"
	me := probed[i]
	var shared, clones, sameMachineID, sameHostname []string
	// Of two nodes that share one, the later gets the fix, so the control planes, which come first, keep theirs
	var newMachineID, rename bool
	for j, other := range probed {
		if j == i || other == nil {
			continue
		}
		name := list[j].Name
		var same []string
		if me.productUUID != "" && me.productUUID == other.productUUID {
			same = append(same, "product UUID")
		}
		for _, a := range me.macs {
			if slices.ContainsFunc(other.macs, func(b nic) bool { return b.mac == a.mac }) {
				same = append(same, "MAC address "+a.mac)
			}
		}
		for _, what := range same {
			if !slices.Contains(shared, what) {
				shared = append(shared, what)
			}
		}
		if len(same) > 0 {
			clones = append(clones, name)
		}
		if me.machineID != "" && me.machineID == other.machineID {
			sameMachineID = append(sameMachineID, name)
			newMachineID = newMachineID || j < i
		}
		if me.hostname != "" && me.hostname == other.hostname {
			sameHostname = append(sameHostname, name)
			rename = rename || j < i
		}
	}

	if len(shared) > 0 {
		var fixes []string
		if slices.Contains(shared, "product UUID") {
			fixes = append(fixes, "a new UUID")
		}
		if slices.ContainsFunc(shared, func(what string) bool { return strings.HasPrefix(what, "MAC") }) {
			fixes = append(fixes, "a new MAC address")
		}
		message := fmt.Sprintf("This server has the same %s as %s, so it's a clone of it or the same server. kubeadm needs every node to have its own: "+
			"give the virtual machine %s in the hypervisor.", joinAnd(shared), joinAnd(clones), joinAnd(fixes))
		if len(sameMachineID) > 0 {
			message += " It has the same machine ID too. " + machineIDFix
		}
		return result(id, title, Failed, "%s", message)
	}

	var warnings []string
	if len(sameMachineID) > 0 {
		warnings = append(warnings, fmt.Sprintf("This server has the same machine ID, from /etc/machine-id, as %s, which a cloned virtual machine keeps unless it's cleared. "+
			"Kubernetes doesn't need it to differ, but systemd expects every machine to have its own, and software that tells servers apart by it can mix them up. %s",
			joinAnd(sameMachineID), machineIDFix))
	}
	if len(sameHostname) > 0 {
		warnings = append(warnings, fmt.Sprintf("This server has the same host name, %s, as %s. Velrod names each node itself, but the Kubernetes docs ask for unique host names, "+
			"and tools that go by host name will mix the servers up.", me.hostname, joinAnd(sameHostname)))
	}
	if len(warnings) > 0 {
		return identityFix(result(id, title, Warning, "%s", strings.Join(warnings, " ")), list[i].Name, me, newMachineID, rename)
	}
	return result(id, title, Passed, "Its host name, MAC addresses, product UUID and machine ID differ from the other nodes'.")
}

// HostKeysCheck is the check whose fix makes a node new SSH host keys, which Velrod then records.
const HostKeysCheck = "hostkeys"

// checkHostKeys compares node i's SSH host keys with every other node's that was probed. A cloned server keeps the
// keys of the one it was cloned from, so either can pose as the other to anything that logs in over SSH.
func checkHostKeys(list []nodes.Node, keys [][]string, i int) Result {
	const title = "SSH host keys"
	var same, later []string
	for j, other := range keys {
		if j == i || other == nil || !slices.ContainsFunc(keys[i], func(k string) bool { return slices.Contains(other, k) }) {
			continue
		}
		same = append(same, list[j].Name)
		// Of two nodes that share them, the later gets the fix, so the control planes, which come first, keep theirs
		if j > i {
			later = append(later, list[j].Name)
		}
	}
	if len(same) == 0 {
		return result(HostKeysCheck, title, Passed, "Its SSH host keys differ from the other nodes'.")
	}
	message := fmt.Sprintf("This server has the same SSH host keys as %s, which a cloned server keeps unless they're made again. "+
		"Either could pose as the other to anything that logs in over SSH, Velrod included.", joinAnd(same))
	if len(later) == len(same) {
		return result(HostKeysCheck, title, Warning, "%s Velrod's fix gives %s new ones, and this server keeps its own.", message, joinAnd(later))
	}
	// The keys from before the first fix are kept, so undoing it can put them back
	return result(HostKeysCheck, title, Warning, "%s", message).withFix("Makes this server new SSH host keys, keeping the old ones in "+oldHostKeys+
		", and has its SSH server use them, then records the new key, so Velrod goes on recognizing it. Anything else that logs in to it over SSH "+
		"will warn that its key changed, until the old one is removed there, with ssh-keygen -R.", false,
		"[ -d "+oldHostKeys+" ] || { install -d -m 0700 "+oldHostKeys+" && cp -p /etc/ssh/ssh_host_* "+oldHostKeys+"/; }",
		"rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub", "ssh-keygen -A", "systemctl try-reload-or-restart ssh.service").
		undoneBy(false, "rm -f /etc/ssh/ssh_host_*_key /etc/ssh/ssh_host_*_key.pub", "mv "+oldHostKeys+"/ssh_host_* /etc/ssh/ && rmdir "+oldHostKeys,
			"systemctl try-reload-or-restart ssh.service")
}

// Where the host keys fix keeps the keys from before it
const oldHostKeys = "/etc/ssh/velrod-host-keys-before"

// identityFix gives r the fix for a copied machine ID, a shared host name, or both. The new host name is the node's
// name, a DNS label, so it's a valid one. me is what the check found, which undoing the fix puts back.
func identityFix(r Result, name string, me *facts, newMachineID, rename bool) Result {
	var commands, undo, does []string
	if newMachineID {
		commands = append(commands, "rm -f /etc/machine-id /run/machine-id /var/lib/dbus/machine-id", "systemd-machine-id-setup",
			"ln -sf /etc/machine-id /var/lib/dbus/machine-id")
		undo = append(undo, "printf '%s\\n' "+shellQuote(me.machineID)+" > /etc/machine-id")
		does = append(does, "gives this server a new machine ID")
	}
	if rename {
		// The name /etc/hosts gives 127.0.1.1, as Debian's installer writes it, changes too, keeping the file from before the first rename
		commands = append(commands, "[ -e "+oldHosts+" ] || cp -p /etc/hosts "+oldHosts, "hostnamectl set-hostname "+shellQuote(name),
			"sed -i -E "+shellQuote(`s/^(127\.0\.1\.1[[:space:]]+).*/\1`+name+"/")+" /etc/hosts")
		undo = append(undo, "hostnamectl set-hostname "+shellQuote(me.hostname), "if [ -e "+oldHosts+" ]; then mv -f "+oldHosts+" /etc/hosts; fi")
		does = append(does, "renames it "+name+", its node name")
	}
	if len(commands) == 0 {
		return r
	}
	summary := strings.Join(does, " and ")
	summary = strings.ToUpper(summary[:1]) + summary[1:]
	if newMachineID {
		// Services read the machine ID when they start, so they all pick up the new one, and the old one when it's back
		return r.withFix(summary+", then restarts it so every service uses the new ID.", true, commands...).undoneBy(true, undo...)
	}
	return r.withFix(summary+".", false, commands...).undoneBy(false, undo...)
}

// Where the identity fix keeps /etc/hosts from before it renames the server
const oldHosts = "/etc/hosts.velrod-bak"

// shellQuote single-quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
