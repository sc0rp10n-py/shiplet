package api

import (
	"context"
	_ "embed"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"

	"github.com/sc0rp10n-py/shiplet/internal/core"
)

//go:embed cloudflare.txt
var cloudflareList string

var cloudflareRanges = parseRanges(cloudflareList)

func parseRanges(text string) []netip.Prefix {
	var out []netip.Prefix
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, netip.MustParsePrefix(line))
	}
	return out
}

func isCloudflare(a netip.Addr) bool {
	a = a.Unmap()
	for _, p := range cloudflareRanges {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// dnsCheck resolves a host and compares it with the server's own addresses.
// ok means every address the host resolves to is one of the server's.
// proxied means at least one address belongs to Cloudflare; the real target
// cannot be seen then, so ok is false.
func (a *API) dnsCheck(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("host")))
	if err := core.ValidHost(host); err != nil {
		writeFields(w, http.StatusUnprocessableEntity, "invalid host", fieldErrors{"host": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.o.DNSTimeout)
	defer cancel()

	var expected []string
	if a.o.ServerIPs != nil {
		var err error
		if expected, err = a.o.ServerIPs(ctx); err != nil {
			a.log.Warn("dns check: server addresses", "err", err)
		}
	}
	lookup := a.o.LookupHost
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	found, err := lookup(ctx, host)
	if err != nil {
		// A host that does not exist is an answer, not a failure.
		a.log.Debug("dns check: lookup", "host", host, "err", err)
		found = nil
	}

	want := map[netip.Addr]bool{}
	for _, s := range expected {
		if ip, err := netip.ParseAddr(s); err == nil {
			want[ip.Unmap()] = true
		}
	}
	ok, proxied := len(found) > 0, false
	for _, s := range found {
		ip, err := netip.ParseAddr(s)
		if err != nil {
			ok = false
			continue
		}
		ip = ip.Unmap()
		if isCloudflare(ip) {
			proxied = true
		}
		if !want[ip] {
			ok = false
		}
	}
	sort.Strings(found)
	sort.Strings(expected)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": ok, "expected": nonNil(expected), "found": nonNil(found), "proxied": proxied,
	})
}
