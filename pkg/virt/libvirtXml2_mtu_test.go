package virt_test

import (
	"strings"
	"testing"

	"github.com/takara9/marmot/pkg/virt"
)

func TestCreateDomainXML_InterfaceMTU(t *testing.T) {
	vs := virt.ServerSpec{
		UUID:      "00000000-0000-0000-0000-000000000002",
		Name:      "vm-mtu-test",
		RAM:       1024 * 1024,
		CountVCPU: 1,
		Machine:   "pc-q35-4.2",
		NetSpecs: []virt.NetSpec{
			{MAC: "52:54:00:00:00:01", Network: "overlay", Alias: "net0", MTU: 1442},
			{MAC: "52:54:00:00:00:02", Network: "default", Alias: "net1"},
		},
	}

	xml, err := virt.CreateDomainXML(vs).Marshal()
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if got := strings.Count(string(xml), "<mtu "); got != 1 {
		t.Fatalf("want exactly one <mtu> element, got %d: %s", got, xml)
	}
	if !strings.Contains(string(xml), `<mtu size="1442">`) {
		t.Fatalf("<mtu size=\"1442\"> is missing: %s", xml)
	}
}
