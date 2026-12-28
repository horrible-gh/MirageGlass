package auth

import (
	"encoding/binary"
	"math/bits"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// trustedProxies are the peers whose X-Forwarded-Proto is believed. The list is
// read the way uvicorn reads FORWARDED_ALLOW_IPS.
type trustedProxies struct {
	everyone  bool
	addresses []netip.Addr
	networks  []netip.Prefix
}

// parseTrustedProxies accepts "*" on its own or a comma-separated list of
// addresses and networks. An entry that is neither matches no peer.
func parseTrustedProxies(list string) trustedProxies {
	if list == "*" {
		return trustedProxies{everyone: true}
	}
	var trusted trustedProxies
	for _, entry := range strings.Split(list, ",") {
		entry = strings.TrimSpace(entry)
		if address, err := netip.ParseAddr(entry); err == nil {
			trusted.addresses = append(trusted.addresses, address)
		} else if network, ok := parseNetwork(entry); ok {
			trusted.networks = append(trusted.networks, network)
		}
	}
	return trusted
}

// parseNetwork accepts a prefix length, a netmask or a host mask after the
// slash. An address with bits outside the mask is not a network.
func parseNetwork(entry string) (netip.Prefix, bool) {
	first, size, _ := strings.Cut(entry, "/")
	address, err := netip.ParseAddr(first)
	if err != nil {
		return netip.Prefix{}, false
	}
	if mask, err := netip.ParseAddr(size); err == nil && mask.Is4() && address.Is4() {
		value := binary.BigEndian.Uint32(mask.AsSlice())
		length := bits.LeadingZeros32(^value)
		if value<<length != 0 {
			length = bits.LeadingZeros32(value)
			if value != ^uint32(0)>>length {
				return netip.Prefix{}, false
			}
		}
		size = strconv.Itoa(length)
	}
	network, err := netip.ParsePrefix(first + "/" + size)
	return network, err == nil && network == network.Masked()
}

// contain reports whether the peer, given as "address:port", is trusted.
func (t trustedProxies) contain(remoteAddr string) bool {
	if t.everyone {
		return true
	}
	peer, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return false
	}
	address := peer.Addr().Unmap()
	return slices.Contains(t.addresses, address) ||
		slices.ContainsFunc(t.networks, func(network netip.Prefix) bool {
			return network.Contains(address.WithZone(""))
		})
}
