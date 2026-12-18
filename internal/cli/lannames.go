package cli

import (
	"context"
	"fmt"
	"io"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/apomonosi/sandboxing/internal/provider"
)

// lanName is an allowlisted hostname that deny-LAN will refuse: every
// address it resolves to (here, on the host, where the Lima proxy and the
// Incus ACL resolve it too) is on the local network, and its rule isn't
// marked to reach the LAN.
type lanName struct {
	Domain  string `json:"domain"`
	Ports   []int  `json:"ports,omitempty"`
	Address string `json:"address"`
}

// lookupHost resolves a name; a variable so tests needn't use DNS.
var lookupHost = func(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, len(addrs))
	for i, a := range addrs {
		out[i] = a.IP
	}
	return out, nil
}

const lanNameTimeout = 3 * time.Second

// findLANNames returns the rules deny-LAN will refuse because their name
// resolves only into the LAN: plain hostname rules (not IP addresses, not
// wildcards, not marked LAN). A name that also resolves to a public
// address isn't one, since that address is used; a name that doesn't
// resolve isn't reported either. Without deny-LAN there are none.
func findLANNames(ctx context.Context, rules []provider.AllowRule, denyLAN bool) []lanName {
	if !denyLAN {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, lanNameTimeout)
	defer cancel()
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out []lanName
	)
	seen := map[string]bool{}
	// A name some LAN-marked rule covers gets through on that rule's
	// ports; a plain rule beside it isn't worth a warning.
	for _, r := range rules {
		if r.OpensLAN() {
			seen[strings.ToLower(strings.TrimSuffix(r.Domain, "."))] = true
		}
	}
	for _, r := range rules {
		host := strings.ToLower(strings.TrimSuffix(r.Domain, "."))
		if r.OpensLAN() || seen[host] || strings.HasPrefix(host, "*.") || net.ParseIP(strings.Trim(host, "[]")) != nil || seen[host+fmt.Sprint(r.Ports)] {
			continue
		}
		seen[host+fmt.Sprint(r.Ports)] = true
		wg.Add(1)
		go func(r provider.AllowRule, host string) {
			defer wg.Done()
			ips, err := lookupHost(ctx, host)
			if err != nil || len(ips) == 0 {
				return
			}
			var private net.IP
			for _, ip := range ips {
				if !ip.IsPrivate() && !ip.IsLinkLocalUnicast() && !ip.IsLoopback() {
					return // a public address: that one is used
				}
				if private == nil {
					private = ip
				}
			}
			mu.Lock()
			out = append(out, lanName{Domain: r.Domain, Ports: r.Ports, Address: private.String()})
			mu.Unlock()
		}(r, host)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out
}

// lanNameEntry is how to allow n as a server on the LAN.
func lanNameEntry(n lanName) string {
	ports := n.Ports
	if len(ports) == 0 {
		ports = []int{443}
	}
	ps := make([]string, len(ports))
	for i, p := range ports {
		ps[i] = fmt.Sprint(p)
	}
	return n.Domain + ":" + strings.Join(ps, ",")
}

// warnLANNames says, for each, that deny-LAN will refuse it and how to
// allow that one server.
func warnLANNames(w io.Writer, names []lanName, how string) {
	for _, n := range names {
		fmt.Fprintf(w, "agentctl: WARNING %s resolves to %s, on your local network, so deny-LAN will refuse it. To allow this one server, %s --allow-lan-host=%s\n", n.Domain, n.Address, how, lanNameEntry(n))
	}
}
