// Package netinfo finds the addresses other hosts can use to reach this node.
package netinfo

import (
	"fmt"
	"net"
	"path"
	"slices"
	"strconv"
	"strings"

	"nixmox/internal/daemon"
	"nixmox/internal/records"
)

var virtual = []string{"docker*", "br-*", "veth*", "virbr*", "podman*", "cni*", "flannel*", "vnet*"}

func matches(name string, patterns []string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool { ok, _ := path.Match(p, name); return ok })
}

// Endpoints lists this node's endpoints, overlay first. NATS endpoints are
// included only when a primary server runs here.
func Endpoints(c daemon.Config, servesNATS bool) []records.Endpoint {
	var out []records.Endpoint
	add := func(network, iface, ip string) {
		e := records.Endpoint{Network: network, Interface: iface, Address: ip,
			HTTP: "http://" + net.JoinHostPort(ip, strconv.Itoa(c.HTTPPort()))}
		if servesNATS {
			e.NATSClient = "nats://" + net.JoinHostPort(ip, strconv.Itoa(c.NATSPort))
			e.NATSRoute = "nats-route://" + net.JoinHostPort(ip, strconv.Itoa(c.RoutePort))
		}
		out = append(out, e)
	}
	if len(c.Advertise) > 0 {
		for _, a := range c.Advertise {
			add("lan", "", a)
		}
		return out
	}
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		if len(c.Interfaces) > 0 && !matches(i.Name, c.Interfaces) || len(c.Interfaces) == 0 && matches(i.Name, virtual) {
			continue
		}
		network := "lan"
		if matches(i.Name, c.OverlayInterfaces) {
			network = "overlay"
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP.To4() == nil || ipnet.IP.IsLinkLocalUnicast() {
				continue
			}
			add(network, i.Name, ipnet.IP.String())
		}
	}
	slices.SortStableFunc(out, func(a, b records.Endpoint) int { return strings.Compare(b.Network, a.Network) })
	return out
}

// Broadcasts lists the IPv4 broadcast addresses of the usable interfaces.
func Broadcasts(c daemon.Config) []net.IP {
	if len(c.Advertise) > 0 {
		return []net.IP{net.IPv4(127, 255, 255, 255)}
	}
	var out []net.IP
	for _, e := range Endpoints(c, false) {
		if e.Network != "lan" {
			continue
		}
		i, err := net.InterfaceByName(e.Interface)
		if err != nil {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.String() == e.Address && len(n.Mask) == 4 {
				ip := n.IP.To4()
				b := make(net.IP, 4)
				for k := range b {
					b[k] = ip[k] | ^n.Mask[k]
				}
				out = append(out, b)
			}
		}
	}
	return out
}

// HTTPFor returns this node's HTTP URL on the network used to reach target.
func HTTPFor(c daemon.Config, target string) (string, error) {
	conn, err := net.Dial("udp4", target)
	if err != nil {
		return "", fmt.Errorf("no route to %s: %w", target, err)
	}
	defer conn.Close()
	ip := conn.LocalAddr().(*net.UDPAddr).IP.String()
	return "http://" + net.JoinHostPort(ip, strconv.Itoa(c.HTTPPort())), nil
}
