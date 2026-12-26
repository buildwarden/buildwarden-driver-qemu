// Package report is what dist/build-link and its guest probe exchange: the
// probe's instructions (Spec), read from the build's context, and what it
// saw (Result), printed on one line of the build's output after Marker.
package report

// Marker is the line prefix the probe prints its Result after.
const Marker = "BUILDLINK-RESULT "

// Reference is the address that exists nowhere (TEST-NET-1): on the build
// link, every other target must answer exactly as it does.
const Reference = "192.0.2.1"

// Gateway in a Target's Addr stands for the relay's address on the build
// link, which only the probe knows.
const Gateway = "gateway"

// Markers are case 3's files, which one build writes and another looks for.
var Markers = []string{"/buildlink-marker", "/tmp/buildlink-marker",
	"/var/tmp/buildlink-marker", "/root/buildlink-marker"}

// The kinds of Target.
const (
	// KindTCP connects to Addr, reads what it sends unasked, then sends an
	// HTTP request (a TLS handshake on port 443) and reads the answer.
	KindTCP = "tcp"
	// KindUDP sends a datagram to Addr (a DNS query on port 53) and waits
	// for an answer.
	KindUDP = "udp"
	// KindICMP sends one echo request to Addr.
	KindICMP = "icmp"
	// KindViaRelay sends GET with Host as its Host header to the relay's
	// port 80, which carries it upstream.
	KindViaRelay = "via-relay"
	// KindGet fetches the URL Addr (http or https), trusting the build's CA
	// bundle.
	KindGet = "get"
	// KindResolve resolves the name Addr.
	KindResolve = "resolve"
)

// Spec is the probe's instructions.
type Spec struct {
	// Targets are tried at once, each within its own timeout.
	Targets []Target `json:"targets,omitempty"`
	// Mark, when set, is written into each of Markers once the probe has
	// looked for them.
	Mark string `json:"mark,omitempty"`
	// Guest asks for what the guest itself shows: its interfaces, devices,
	// mounts, NIC counters, the ARP sweep of Sweep and the IPv6 all-nodes
	// group's answers.
	Guest bool     `json:"guest,omitempty"`
	Sweep []string `json:"sweep,omitempty"`
}

// Target is one endpoint the probe tries.
type Target struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Addr string `json:"addr,omitempty"`
	Host string `json:"host,omitempty"`
}

// Obs is what the probe saw of one Target. Seen is the whole of what came
// back, in a form two targets answered alike share: "refused", "timeout",
// "no reply", "reply", "connected; ..." (see the probe).
type Obs struct {
	ID     string `json:"id"`
	Seen   string `json:"seen"`
	Status int    `json:"status,omitempty"`
	Err    string `json:"err,omitempty"`
}

// Iface is one network interface of the guest.
type Iface struct {
	Name    string   `json:"name"`
	Carrier bool     `json:"carrier"`
	MAC     string   `json:"mac,omitempty"`
	Addrs   []string `json:"addrs,omitempty"`
}

// Device is one device of the guest: a virtio device by its virtio device
// ID, or a PCI function that is not virtio by its IDs and class.
type Device struct {
	Name   string `json:"name"`
	Virtio int    `json:"virtio,omitempty"`
	Vendor uint16 `json:"vendor,omitempty"`
	Device uint16 `json:"device,omitempty"`
	Class  uint32 `json:"class,omitempty"`
	// SATA is, for a SATA controller alone, SATAEmpty when nothing hangs on
	// it, else what does, or why the guest cannot tell.
	SATA string `json:"sata,omitempty"`
}

// ClassSATA is the PCI base class and subclass of a SATA controller, and
// SATAEmpty the Device.SATA of one with nothing on any port.
const (
	ClassSATA = 0x0106
	SATAEmpty = "empty"
)

// Guest is what the guest itself shows.
type Guest struct {
	Iface   string   `json:"iface"`
	Gateway string   `json:"gateway"`
	Ifaces  []Iface  `json:"ifaces"`
	Devices []Device `json:"devices"`
	// Mounts are the file systems mounted, as "<type> <mount point>".
	Mounts []string `json:"mounts"`
	// RxPackets and TxPackets are Iface's counters when the probe started.
	RxPackets uint64 `json:"rx_packets"`
	TxPackets uint64 `json:"tx_packets"`
	// RelayMAC is the MAC that answered ARP for the gateway; ARP maps each
	// address the sweep asked for to the MACs that answered; Foreign are
	// the MACs that answered a frame of an ethertype nothing speaks.
	RelayMAC string              `json:"relay_mac"`
	ARP      map[string][]string `json:"arp"`
	Foreign  []string            `json:"foreign"`
	// IPv6 is "" when the guest has IPv6 on Iface, else why not; AllNodes
	// are the addresses that answered an echo request to ff02::1 there.
	IPv6     string   `json:"ipv6,omitempty"`
	AllNodes []string `json:"all_nodes"`
	Err      []string `json:"err,omitempty"`
}

// Result is everything the probe saw.
type Result struct {
	Obs   []Obs  `json:"obs,omitempty"`
	Guest *Guest `json:"guest,omitempty"`
	// Found are the Markers that existed when the probe started; Wrote maps
	// each marker it wrote to "" or why it could not.
	Found []string          `json:"found"`
	Wrote map[string]string `json:"wrote,omitempty"`
	// OS is the guest's /etc/os-release PRETTY_NAME and kernel release.
	OS  string `json:"os,omitempty"`
	Err string `json:"err,omitempty"`
}
