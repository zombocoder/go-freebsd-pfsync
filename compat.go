package pfsync

import (
	"context"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// PeerInfo is what orchestration knows about the peer; the library cannot
// observe the peer itself. Zero fields are unknown.
type PeerInfo struct {
	// Version is the message version the peer's pfsync interface uses.
	Version Version `json:"version,omitempty"`
	// Versions are the versions the peer's kernel supports.
	Versions []Version `json:"versions,omitempty"`
	// PFChecksum is the peer's pf ruleset checksum, as pfctl -si -v
	// prints it ("0x..." or plain hex).
	PFChecksum string `json:"pf_checksum,omitempty"`
}

// Verdict is the outcome of a compatibility check.
type Verdict string

// Verdicts.
const (
	Compatible   Verdict = "compatible"
	Incompatible Verdict = "incompatible"
	// VerdictUnknown: nothing proves incompatibility, but whether the
	// peer decodes this side's version is not known.
	VerdictUnknown Verdict = "unknown"
)

// Finding is one result of a compatibility check.
type Finding struct {
	// Severity: "error" (replication fails), "warning" (it works, with
	// consequences), "info".
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// Compatibility is the report of Compatibility.
type Compatibility struct {
	Verdict       Verdict   `json:"verdict"`
	Interface     string    `json:"interface"`
	LocalVersion  Version   `json:"local_version"`
	LocalVersions []Version `json:"local_versions"`
	PeerVersion   Version   `json:"peer_version,omitempty"`
	// Common lists the versions both kernels support, when the peer's
	// are known.
	Common []Version `json:"common,omitempty"`
	// LocalPFChecksum is this node's pf ruleset checksum; "" when pf's
	// status was not readable.
	LocalPFChecksum string    `json:"local_pf_checksum,omitempty"`
	Findings        []Finding `json:"findings"`
}

// Compatibility compares the local pfsync interface ("" is
// DefaultInterface) with what orchestration says about the peer. It
// never changes the version: a rolling upgrade picks one both sides
// support (see Common) and sets it on both, deliberately.
func (c *Client) Compatibility(ctx context.Context, name string, peer PeerInfo) (Compatibility, error) {
	if name == "" {
		name = DefaultInterface
	}
	done, err := c.use()
	if err != nil {
		return Compatibility{}, opErr("compatibility", name, err)
	}
	defer done()
	r, err := c.compatibility(ctx, name, peer)
	if err != nil {
		return Compatibility{}, opErr("compatibility", name, err)
	}
	return r, nil
}

func (c *Client) compatibility(ctx context.Context, name string, peer PeerInfo) (Compatibility, error) {
	peerSum, err := normChecksum(peer.PFChecksum)
	if err != nil {
		return Compatibility{}, err
	}
	caps, err := c.ready(ctx)
	if err != nil {
		return Compatibility{}, err
	}
	ifs, err := c.b.interfaces()
	if err != nil {
		return Compatibility{}, err
	}
	i, ok := findIface(ifs, name)
	if !ok {
		return Compatibility{}, fmt.Errorf("%w: no interface %s", ErrNotFound, name)
	}
	st, err := c.status(i, ifs)
	if err != nil {
		return Compatibility{}, err
	}
	r := Compatibility{
		Verdict:       Compatible,
		Interface:     name,
		LocalVersion:  st.Version,
		LocalVersions: caps.Versions,
		PeerVersion:   peer.Version,
	}
	find := func(sev, format string, a ...any) {
		r.Findings = append(r.Findings, Finding{Severity: sev, Message: fmt.Sprintf(format, a...)})
		if sev == "error" {
			r.Verdict = Incompatible
		}
	}

	// The configured version is the format a node sends; a receiver
	// decodes every action its kernel knows, whatever its own setting,
	// and counts an unknown one as badact (pfsync_input). So each side
	// must send a version the other's kernel supports.
	if len(peer.Versions) > 0 {
		for _, v := range caps.Versions {
			if slices.Contains(peer.Versions, v) {
				r.Common = append(r.Common, v)
			}
		}
		if len(r.Common) == 0 {
			find("error", "no message version in common: local %v, peer %v", caps.Versions, peer.Versions)
		}
		if !slices.Contains(peer.Versions, st.Version) {
			find("error", "the peer's kernel cannot decode local version %d (it supports %v): it drops these messages (badact)", st.Version, peer.Versions)
		}
	}
	switch {
	case peer.Version == 0:
		find("info", "the peer's message version is unknown")
	case !slices.Contains(caps.Versions, peer.Version):
		find("error", "this kernel cannot decode the peer's version %d (it supports %v): it drops those messages (badact)", peer.Version, caps.Versions)
	case peer.Version == st.Version:
		find("info", "both sides send message version %d", st.Version)
	default:
		find("warning", "the sides send different message versions (local %d, peer %d); each kernel decodes both, as during a rolling upgrade, but states lose what the older format lacks", st.Version, peer.Version)
	}
	if len(peer.Versions) == 0 && r.Verdict != Incompatible {
		// Without the peer's supported versions, whether it can decode
		// what this side sends is not known.
		if peer.Version != st.Version {
			r.Verdict = VerdictUnknown
			find("info", "the peer's supported versions are unknown: whether it decodes version %d is not proven", st.Version)
		}
	}

	pf, err := c.b.pfStatus()
	if err == nil && pf.Checksum != nil {
		r.LocalPFChecksum = hex.EncodeToString(pf.Checksum)
	}
	switch {
	case peerSum == "":
		find("info", "the peer's pf ruleset checksum is unknown")
	case r.LocalPFChecksum == "":
		find("info", "the local pf ruleset checksum is not readable (needs read access to /dev/pf)")
	case peerSum != r.LocalPFChecksum:
		find("warning", "the pf rulesets differ (checksums %s and %s): replicated states may refer to rules the other side lacks, and no-sync rules may differ", r.LocalPFChecksum, peerSum)
	default:
		find("info", "the pf rulesets match")
	}
	return r, nil
}

// normChecksum accepts pfctl's "0x..." or plain hex, 16 bytes.
func normChecksum(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	h := strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X"))
	if b, err := hex.DecodeString(h); err != nil || len(b) != 16 {
		return "", fmt.Errorf("%w: pf checksum %q is not 16 bytes of hex", ErrInvalid, s)
	}
	return h, nil
}
