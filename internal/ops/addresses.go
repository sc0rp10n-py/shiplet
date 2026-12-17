package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"slices"
)

// serverIPsKey holds the server's public addresses as a JSON array of
// strings. The API's DNS check reads it.
const serverIPsKey = "server_ips"

// cgnat is shared address space (carrier-grade NAT, Tailscale). It is not
// private in Go's eyes, but it is not public either.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// RecordAddresses stores the global unicast, non-private addresses of the
// server's network interfaces. Call it when the worker starts. The worker
// uses the host network, so these are the host's addresses. A server behind
// NAT has none here; the list is then empty.
func (o *Ops) RecordAddresses(ctx context.Context) error {
	addrs, err := o.addrs()
	if err != nil {
		return fmt.Errorf("list network addresses: %w", err)
	}
	body, err := json.Marshal(publicIPs(addrs))
	if err != nil {
		return err
	}
	return o.st.SetSetting(ctx, serverIPsKey, body)
}

// interfaceAddrs lists the addresses of interfaces that are up.
func interfaceAddrs() ([]net.Addr, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var all []net.Addr
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		list, err := i.Addrs()
		if err != nil {
			continue
		}
		all = append(all, list...)
	}
	return all, nil
}

// publicIPs picks the public addresses, sorted, without duplicates. It never
// returns nil, so the stored JSON is "[]" rather than "null".
func publicIPs(addrs []net.Addr) []string {
	out := []string{}
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		if !addr.IsGlobalUnicast() || addr.IsPrivate() || cgnat.Contains(addr) {
			continue
		}
		out = append(out, addr.String())
	}
	slices.Sort(out)
	return slices.Compact(out)
}
