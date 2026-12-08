package nodes

import "strings"

// Identity is the server behind a Node, as its kubelet reports it in the Node's status: the server's machine ID, and
// the system UUID its firmware gives it, which tells apart cloned servers that share a machine ID.
type Identity struct{ MachineID, SystemUUID string }

// IdentityCommand prints the server's machine ID, then its system UUID when it has one, as a server without firmware
// tables doesn't. Only root can read the system UUID.
const IdentityCommand = "cat /etc/machine-id && { cat /sys/class/dmi/id/product_uuid 2>/dev/null || true; }"

// ParseIdentity reads what IdentityCommand printed, and whether it printed a machine ID.
func ParseIdentity(out string) (Identity, bool) {
	lines := strings.Fields(out)
	if len(lines) == 0 {
		return Identity{}, false
	}
	id := Identity{MachineID: lines[0]}
	if len(lines) > 1 {
		id.SystemUUID = lines[1]
	}
	return id, true
}

// Same says whether a and b are one server. Both need a machine ID; system UUIDs count only when both have one, as a
// server without firmware tables has none.
func (a Identity) Same(b Identity) bool {
	norm := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	if norm(a.MachineID) == "" || norm(a.MachineID) != norm(b.MachineID) {
		return false
	}
	return norm(a.SystemUUID) == "" || norm(b.SystemUUID) == "" || norm(a.SystemUUID) == norm(b.SystemUUID)
}
