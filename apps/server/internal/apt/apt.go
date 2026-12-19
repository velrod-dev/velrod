// Package apt writes the commands Velrod changes a node's packages with, each waiting for another package manager on
// the node, such as unattended-upgrades, to finish first rather than fail on dpkg's lock.
package apt

// lockWait is how long a command waits for another package manager to finish, in seconds
const lockWait = "300"

// Get is apt-get without questions: it keeps config files changed on the server, and waits for another package
// manager to finish.
const Get = "DEBIAN_FRONTEND=noninteractive apt-get -q -y -o DPkg::Lock::Timeout=" + lockWait +
	" -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold"

// WaitForLock runs cmd once no other package manager holds dpkg's frontend lock, or once it has waited as long as Get
// would. It's for commands that fail at once while the lock is held, as apt-mark does whatever DPkg::Lock::Timeout
// says, and dpkg does (tried on Debian 13, apt 3.0.4 and dpkg 1.22.22, 2026-12-08). lslocks comes with util-linux,
// which every Debian and Ubuntu has.
func WaitForLock(cmd string) string {
	return waitFor("/var/lib/dpkg/lock-frontend", cmd)
}

// WaitForLists runs cmd once no other package manager is updating the package lists, as apt-daily does, or once it has
// waited as long as Get would. apt-get update fails at once on their lock whatever DPkg::Lock::Timeout says (tried on
// Debian 13, apt 3.0.4, 2026-12-19).
func WaitForLists(cmd string) string {
	return waitFor("/var/lib/apt/lists/lock", cmd)
}

// Update is apt-get update, waiting for another package manager to finish updating the package lists
var Update = WaitForLists(Get + " update")

// waitFor runs cmd once no process holds lock, or once it has waited as long as Get would
func waitFor(lock, cmd string) string {
	return "timeout " + lockWait + " sh -c 'while lslocks -n -o PATH | grep -qx " + lock + "; do sleep 1; done'; " + cmd
}
