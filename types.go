package pfsync

import (
	"net/netip"
	"time"

	"github.com/zombocoder/go-freebsd-pfsync/internal/abi"
)

// DefaultInterface is the pfsync interface's name. The kernel allows one
// per VNET and refuses any other unit.
const DefaultInterface = "pfsync0"

// Version is a pfsync message version (ifconfig's "version"). Peers
// must use the same version.
type Version uint32

// Message versions.
const (
	Version1301 Version = abi.Version1301 // FreeBSD 13.1 to 13.x
	Version1400 Version = abi.Version1400 // FreeBSD 14.x (default there)
	Version1500 Version = abi.Version1500 // FreeBSD 15.x (default there)
)

// The default multicast groups. A peer equal to one of them selects
// multicast, which is also what an unset peer means.
var (
	MulticastGroup  = abi.GroupInet  // 224.0.0.240
	MulticastGroup6 = abi.GroupInet6 // ff12::f0
)

// Capabilities describe what the running system offers.
type Capabilities struct {
	PF     bool `json:"pf"`     // pf(4) is loaded
	PFSync bool `json:"pfsync"` // pfsync(4) is loaded
	// Interfaces lists the existing pfsync interfaces.
	Interfaces []string `json:"interfaces"`
	// MaxInterfaces is how many pfsync interfaces a VNET can have (1).
	MaxInterfaces int `json:"max_interfaces"`
	// Versions are the message versions this release accepts, and
	// DefaultVersion the one a new interface uses.
	Versions       []Version `json:"versions"`
	DefaultVersion Version   `json:"default_version"`
	// PeerFamilies are the address families of a sync peer.
	PeerFamilies []string `json:"peer_families"`
	// OSRelDate is kern.osreldate.
	OSRelDate int `json:"osreldate"`
	// Reason explains a missing capability.
	Reason string `json:"reason,omitempty"`
}

// Status is a pfsync interface as the kernel reports it.
type Status struct {
	Interface string `json:"interface"`
	Index     int    `json:"index"`
	// Enabled: the interface is up (IFF_UP); pfsync processes and sends
	// state updates only then.
	Enabled bool `json:"enabled"`
	// SyncDevice is the interface updates are sent on; "" when none.
	SyncDevice string `json:"sync_device"`
	// SyncPeer is the configured peer; MulticastGroup or MulticastGroup6
	// for multicast, and invalid before the first configuration.
	// Link-local IPv6 peers carry their zone.
	SyncPeer netip.Addr `json:"sync_peer,omitzero"`
	// Multicast: updates go to a multicast group, not a unicast peer.
	Multicast  bool    `json:"multicast"`
	MaxUpdates uint8   `json:"max_updates"`
	Defer      bool    `json:"defer"`
	Version    Version `json:"version"`
	// SyncOK is the kernel's PFSYNCF_OK (ifconfig's "syncok"): false
	// from a configuration with a sync device until a bulk update
	// completes or the kernel gives up on it (about a minute); while it
	// is false, pfsync adds net.pfsync.carp_demotion_factor to the CARP
	// demotion. The kernel does not say which of the two ended it.
	SyncOK     bool      `json:"sync_ok"`
	MTU        int       `json:"mtu"`
	ObservedAt time.Time `json:"observed_at"`
}

// Config is the desired configuration of a pfsync interface. Nil fields
// are left as they are.
type Config struct {
	// Interface defaults to DefaultInterface.
	Interface string `json:"interface,omitempty"`
	// SyncDevice: "" removes the sync device, which stops replication.
	SyncDevice *string `json:"sync_device,omitempty"`
	// SyncPeer: a unicast peer, or MulticastGroup/MulticastGroup6 for
	// multicast. A link-local IPv6 peer needs the sync device as zone.
	SyncPeer *netip.Addr `json:"sync_peer,omitempty"`
	// MaxUpdates is how many updates of a state are merged before one is
	// sent (ifconfig's maxupd, 0..255; the kernel's default is 128).
	MaxUpdates *uint8 `json:"max_updates,omitempty"`
	// Defer holds the first packet of a new state until the peer
	// acknowledges the state (or net.pfsync.defer_delay passes).
	Defer *bool `json:"defer,omitempty"`
	// Version is the message version; it is never changed unless set.
	Version *Version `json:"version,omitempty"`
	// Enabled brings the interface up or down.
	Enabled *bool `json:"enabled,omitempty"`
}

// EnsureOptions control Ensure.
type EnsureOptions struct {
	// DryRun reads, validates and plans, and writes nothing.
	DryRun bool
	// Create creates the interface when it does not exist.
	Create bool
	// AllowDisruption permits changes that interrupt replication: any
	// configuration write while a sync device is or will be set (the
	// kernel then requests a full state table from the peer and demotes
	// CARP until it arrives), and disabling a configured interface.
	AllowDisruption bool
}

// DestroyOptions control Destroy.
type DestroyOptions struct {
	// AllowConfigured permits destroying an interface with a sync
	// device, which stops replication.
	AllowConfigured bool
}

// StepOp is one kind of change.
type StepOp string

// Change kinds.
const (
	OpCreate    StepOp = "create-interface"
	OpConfigure StepOp = "configure"
	OpEnable    StepOp = "enable"
	OpDisable   StepOp = "disable"
)

// StepStatus is the outcome of one change.
type StepStatus string

// Change outcomes.
const (
	StepPlanned        StepStatus = "planned"         // dry run: would be done
	StepApplied        StepStatus = "applied"         // done and read back
	StepFailed         StepStatus = "failed"          // not done; nothing changed
	StepSkipped        StepStatus = "skipped"         // not attempted after an earlier failure
	StepRolledBack     StepStatus = "rolled-back"     // done, then undone after a later failure
	StepRollbackFailed StepStatus = "rollback-failed" // done; undoing failed
	StepNotRolledBack  StepStatus = "not-rolled-back" // done; left in place (see Recovery)
	StepPartial        StepStatus = "partial"         // the kernel applied part of it (see Changes and Recovery)
	StepIndeterminate  StepStatus = "indeterminate"   // the outcome is unknown: read the state
)

// Step is one change and its outcome.
type Step struct {
	Op       StepOp     `json:"op"`
	Changes  []string   `json:"changes,omitempty"` // "maxupd 128 -> 64"
	Status   StepStatus `json:"status"`
	Error    string     `json:"error,omitempty"`
	Recovery string     `json:"recovery,omitempty"`
}

// Result reports Ensure.
type Result struct {
	Interface string `json:"interface"`
	DryRun    bool   `json:"dry_run"`
	Changed   bool   `json:"changed"` // the system was changed
	// Disruptive: the plan interrupts replication (see AllowDisruption).
	Disruptive bool     `json:"disruptive"`
	Steps      []Step   `json:"steps"`
	Warnings   []string `json:"warnings,omitempty"`
}

// Report is the outcome of Validate.
type Report struct {
	Interface string `json:"interface"`
	// Warnings are conditions that do not stop the configuration but
	// are likely mistakes.
	Warnings []string `json:"warnings,omitempty"`
}
