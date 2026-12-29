package networkfabric

import (
	"errors"
	"syscall"
	"testing"

	"github.com/vishvananda/netlink"
)

func TestEnsureLinkAddressRemovesStaleAddresses(t *testing.T) {
	link := &netlink.Dummy{LinkAttrs: netlink.LinkAttrs{Name: "mmt-addr-test"}}
	if err := netlink.LinkAdd(link); errors.Is(err, syscall.EPERM) {
		t.Skip("requires CAP_NET_ADMIN")
	} else if err != nil {
		t.Fatalf("LinkAdd() error = %v", err)
	}
	t.Cleanup(func() { _ = netlink.LinkDel(link) })

	for _, cidr := range []string{"192.0.2.1/24", "192.0.2.2/24", "198.51.100.1/24"} {
		if err := ensureLinkAddress(link, cidr); err != nil {
			t.Fatalf("ensureLinkAddress(%s) error = %v", cidr, err)
		}
		addrs, err := netlink.AddrList(link, netlink.FAMILY_V4)
		if err != nil {
			t.Fatalf("AddrList() error = %v", err)
		}
		if len(addrs) != 1 || addrs[0].IPNet.String() != cidr {
			t.Fatalf("addresses = %v, want only %s", addrs, cidr)
		}
	}
}
