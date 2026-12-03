package db_test

import (
	"fmt"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

var _ = Describe("IPAM の付け替え", Ordered, func() {
	port := "16381"
	url := fmt.Sprintf("http://127.0.0.1:%s", port)
	var containerID string
	var v *db.Database

	BeforeAll(func(ctx SpecContext) {
		cmd := exec.Command("docker", "run", "-d", "--rm", "-p", fmt.Sprintf("%s:2379", port), "ghcr.io/takara9/etcd:3.6.5")
		output, err := cmd.CombinedOutput()
		if err != nil {
			Fail(fmt.Sprintf("Failed to start container: %s, %v", string(output), err))
		}
		containerID = string(output[:12])
		time.Sleep(10 * time.Second)

		v, err = db.NewDatabase(url)
		Expect(err).NotTo(HaveOccurred())
	}, NodeTimeout(30*time.Second))

	AfterAll(func(ctx SpecContext) {
		_, _ = exec.Command("docker", "stop", containerID).CombinedOutput()
	}, NodeTimeout(20*time.Second))

	newHead := func(name, node string) api.VirtualNetwork {
		labels := map[string]interface{}{}
		db.SetNetworkSyncLabels(labels, "head", "", node)
		n, err := v.CreateVirtualNetwork(api.VirtualNetwork{
			Metadata: api.Metadata{Name: name, NodeName: util.StringPtr(node), Labels: &labels},
		})
		Expect(err).NotTo(HaveOccurred())
		return n
	}

	var from, to api.VirtualNetwork
	var ipnetID string

	It("IP ネットワークと割り当て記録を、同名の別ネットワークへ移す", func() {
		from = newHead("rehome-hb", "node-a")
		// 同名の head は CreateVirtualNetwork で作れないため、別名で作って改名する
		to = newHead("rehome-hb-b", "node-b")
		to.Metadata.Name = "rehome-hb"
		Expect(v.UpdateVirtualNetworkById(api.VirtualNetworkID(to), to)).To(Succeed())
		id, err := v.CreateIpNetwork(api.VirtualNetworkID(from), &api.IPNetwork{AddressMaskLen: util.StringPtr("192.168.60.0/24")})
		Expect(err).NotTo(HaveOccurred())
		ipnetID = id
		from.Spec.IpNetworkId = &ipnetID
		Expect(v.UpdateVirtualNetworkById(api.VirtualNetworkID(from), from)).To(Succeed())
		for _, owner := range []string{"vm-1", "vm-2"} {
			_, _, err := v.AllocateIP(api.VirtualNetworkID(from), ipnetID, owner)
			Expect(err).NotTo(HaveOccurred())
		}

		target, err := v.FindIPAMRehomeTarget(from)
		Expect(err).NotTo(HaveOccurred())
		Expect(api.VirtualNetworkID(target)).To(Equal(api.VirtualNetworkID(to)))

		Expect(v.RehomeIPNetwork(api.VirtualNetworkID(from), api.VirtualNetworkID(to))).To(Succeed())

		ips, err := v.GetAllocatedIPs(api.VirtualNetworkID(to), ipnetID)
		Expect(err).NotTo(HaveOccurred())
		Expect(ips).To(HaveLen(2))
		gotTo, err := v.GetVirtualNetworkById(api.VirtualNetworkID(to))
		Expect(err).NotTo(HaveOccurred())
		Expect(*gotTo.Spec.IpNetworkId).To(Equal(ipnetID))
		gotFrom, err := v.GetVirtualNetworkById(api.VirtualNetworkID(from))
		Expect(err).NotTo(HaveOccurred())
		Expect(gotFrom.Spec.IpNetworkId).To(BeNil())

		_, err = v.GetIpNetworkById(api.VirtualNetworkID(from), ipnetID)
		Expect(err).To(MatchError(db.ErrNotFound))
	})

	It("付け替えた後の IP の解放と再割り当てが、新しいネットワークで動く", func() {
		Expect(v.ReleaseIPsByHostID("vm-1")).To(Succeed())
		ips, err := v.GetAllocatedIPs(api.VirtualNetworkID(to), ipnetID)
		Expect(err).NotTo(HaveOccurred())
		Expect(ips).To(HaveLen(1))

		ip, _, err := v.AllocateIP(api.VirtualNetworkID(to), ipnetID, "vm-3")
		Expect(err).NotTo(HaveOccurred())
		Expect(ip).NotTo(Equal(*ips[0].HostId))
	})

	It("付け替え先が IP ネットワークを持つ場合は拒否し、何も変更しない", func() {
		// この時点で IPAM は to にある。from にも別の IP ネットワークを作る
		id, err := v.CreateIpNetwork(api.VirtualNetworkID(from), &api.IPNetwork{AddressMaskLen: util.StringPtr("192.168.61.0/24")})
		Expect(err).NotTo(HaveOccurred())
		other := id
		from.Spec.IpNetworkId = &other
		Expect(v.UpdateVirtualNetworkById(api.VirtualNetworkID(from), from)).To(Succeed())

		err = v.RehomeIPNetwork(api.VirtualNetworkID(to), api.VirtualNetworkID(from))
		Expect(err).To(HaveOccurred())

		ips, err := v.GetAllocatedIPs(api.VirtualNetworkID(to), ipnetID)
		Expect(err).NotTo(HaveOccurred())
		Expect(ips).To(HaveLen(2))
	})

	It("IP ネットワークの無いネットワークからは付け替えられない", func() {
		none := newHead("rehome-none", "node-a")
		err := v.RehomeIPNetwork(api.VirtualNetworkID(none), api.VirtualNetworkID(from))
		Expect(err).To(HaveOccurred())
	})

	It("同名の head が無ければ ErrNotFound を返す", func() {
		alone := newHead("rehome-alone", "node-a")
		_, err := v.FindIPAMRehomeTarget(alone)
		Expect(err).To(MatchError(db.ErrNotFound))
	})
})
