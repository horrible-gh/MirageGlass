package auth

import "testing"

func TestTrustedProxyList(t *testing.T) {
	for _, item := range []struct {
		list, peer string
		want       bool
	}{
		{"127.0.0.1,::1", "127.0.0.1:5000", true},
		{"127.0.0.1,::1", "[::1]:5000", true},
		{"127.0.0.1,::1", "10.0.0.9:5000", false},
		{"*", "203.0.113.7:5000", true},
		{"", "127.0.0.1:5000", false},
		{"10.0.0.9", "127.0.0.1:5000", false},
		{" 10.0.0.8 , 10.0.0.9 ", "10.0.0.9:5000", true},
		{"10.0.0.9", "10.0.0.90:5000", false},
		{"10.0.0.9", "[::ffff:10.0.0.9]:5000", true},
		{"10.0.0.0/24", "10.0.0.9:5000", true},
		{"10.0.0.0/24", "10.0.1.9:5000", false},
		{"10.0.0.0/255.255.255.0", "10.0.0.9:5000", true},
		{"10.0.0.0/255.255.255.0", "10.0.1.9:5000", false},
		{"10.0.0.0/0.0.0.255", "10.0.0.9:5000", true},
		{"10.0.0.0/255.0.255.0", "10.0.0.9:5000", false},
		{"2001:db8::/32", "[2001:db8::7]:5000", true},
		{"2001:DB8:0:0::7", "[2001:db8::7]:5000", true},
		{"fe80::/64", "[fe80::7%eth0]:5000", true},
		// uvicorn treats these entries as names, which no address equals.
		{"10.0.0.9/24", "10.0.0.9:5000", false},
		{"127.0.0.1,*", "10.0.0.9:5000", false},
		{"proxy.internal", "10.0.0.9:5000", false},
		{"127.0.0.1", "not an address", false},
	} {
		if got := parseTrustedProxies(item.list).contain(item.peer); got != item.want {
			t.Errorf("list %q, peer %s: %v", item.list, item.peer, got)
		}
	}
}
