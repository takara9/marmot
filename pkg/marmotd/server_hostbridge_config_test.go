package marmotd

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func TestHostBridgeConfigDefaults(t *testing.T) {
	orig := CurrentConfig()
	cfg := *orig
	cfg.HostBridgeDefault = &HostBridgeDefaultConfig{
		Netmasklen: 24,
		Nameservers: HostBridgeNameserversConfig{
			Addresses: []string{"8.8.8.8"},
			Search:    []string{"labo.local"},
		},
		Routes: []HostBridgeRouteConfig{{To: "default", Via: "192.168.1.1"}},
	}
	SetRuntimeConfig(&cfg)
	t.Cleanup(func() {
		SetRuntimeConfig(orig)
	})

	routes := hostBridgeRoutesFromConfig()
	if routes == nil || len(*routes) != 1 {
		t.Fatalf("hostBridgeRoutesFromConfig() = %v, want 1 route", routes)
	}
	if (*routes)[0].To == nil || *(*routes)[0].To != "default" {
		t.Fatalf("route to = %v, want default", (*routes)[0].To)
	}

	ns := hostBridgeNameserversFromConfig()
	if ns == nil || ns.Addresses == nil || len(*ns.Addresses) != 1 {
		t.Fatalf("hostBridgeNameserversFromConfig() = %v, want one address", ns)
	}
	if ns.Search == nil || len(*ns.Search) != 1 || (*ns.Search)[0] != "labo.local" {
		t.Fatalf("search domains = %v, want [labo.local]", ns.Search)
	}

	nic := api.NetworkInterface{}
	applyHostBridgeDefaultsFromConfig(&nic)
	if nic.Netmasklen == nil || *nic.Netmasklen != 24 {
		t.Fatalf("netmasklen = %v, want 24", nic.Netmasklen)
	}
	if nic.Routes == nil || len(*nic.Routes) != 1 {
		t.Fatalf("routes = %v, want one route", nic.Routes)
	}
	if nic.Nameservers == nil || nic.Nameservers.Addresses == nil || len(*nic.Nameservers.Addresses) != 1 {
		t.Fatalf("nameservers = %v, want one address", nic.Nameservers)
	}
}

func TestEnsureHostBridgeIPNetworkRequiresConfig(t *testing.T) {
	orig := CurrentConfig()
	cfg := *orig
	cfg.HostBridgeIPNetAddr = ""
	cfg.HostBridgeIPAddrStart = ""
	cfg.HostBridgeIPAddrEnd = ""
	SetRuntimeConfig(&cfg)
	t.Cleanup(func() {
		SetRuntimeConfig(orig)
	})

	m := &Marmot{}
	vnet := &api.VirtualNetwork{}
	api.SetVirtualNetworkID(vnet, "abcde")
	vnet.Spec.IpNetworkId = util.StringPtr("")

	_, err := m.ensureHostBridgeIPNetwork(vnet)
	if err == nil {
		t.Fatal("ensureHostBridgeIPNetwork() error = nil, want error")
	}
}

func TestEnsureHostBridgeIPNetworkConfigChange(t *testing.T) {
	database := newGatewayKeySyncTestDatabase(t)
	vnetID := uuid.NewString()[:5]
	vnet := api.VirtualNetwork{Metadata: api.Metadata{Name: "host-bridge"}}
	api.SetVirtualNetworkID(&vnet, vnetID)
	if err := database.PutJSON(db.NetworkPrefix+"/"+vnetID, vnet); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.DeleteJSON(db.NetworkPrefix + "/" + vnetID); err != nil {
			t.Errorf("delete virtual network: %v", err)
		}
	})

	original := CurrentConfig()
	cfg := *original
	cfg.HostBridgeIPNetAddr = "192.168.1.0/24"
	cfg.HostBridgeIPAddrStart = "192.168.1.200"
	cfg.HostBridgeIPAddrEnd = "192.168.1.250"
	cfg.HostBridgeDefault = nil
	SetRuntimeConfig(&cfg)
	t.Cleanup(func() { SetRuntimeConfig(original) })

	m := &Marmot{Db: database}
	oldPool, err := m.ensureHostBridgeIPNetwork(&vnet)
	if err != nil {
		t.Fatalf("initialize pool: %v", err)
	}
	t.Cleanup(func() {
		if err := database.DeleteIpNetworkById(vnetID, oldPool.Id); err != nil {
			t.Errorf("delete pool: %v", err)
		}
	})
	address, _, err := database.AllocateIPOnNetwork(vnetID, oldPool.Id, "hostbridge-test-vm-"+vnetID, oldPool)
	if err != nil {
		t.Fatalf("allocate old IP: %v", err)
	}
	t.Cleanup(func() {
		if err := database.ReleaseIP(vnetID, oldPool.Id, address); err != nil {
			t.Errorf("release old IP: %v", err)
		}
	})
	vip, _, err := database.AllocateIPOnNetwork(vnetID, oldPool.Id, "service.namespace.cluster.example", oldPool)
	if err != nil {
		t.Fatalf("allocate VIP: %v", err)
	}
	t.Cleanup(func() {
		if err := database.ReleaseIP(vnetID, oldPool.Id, vip); err != nil {
			t.Errorf("release VIP: %v", err)
		}
	})
	serverID := uuid.NewString()[:5]
	nics := []api.NetworkInterface{{Networkname: "host-bridge", Networkid: vnetID, Address: util.StringPtr(address)}}
	server := api.Server{
		Metadata: api.Metadata{Name: "hostbridge-test-vm-" + vnetID},
		Spec:     api.ServerSpec{NetworkInterface: &nics},
		Status:   &api.Status{StatusCode: db.SERVER_PROVISIONING, Status: util.StringPtr(db.ServerStatus[db.SERVER_PROVISIONING])},
	}
	api.SetServerID(&server, serverID)
	if err := database.PutJSON(db.ServerPrefix+"/"+serverID, server); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.DeleteServerById(serverID); err != nil {
			t.Errorf("delete server: %v", err)
		}
	})

	cfg.HostBridgeDefault = &HostBridgeDefaultConfig{
		Nameservers: HostBridgeNameserversConfig{Addresses: []string{"10.1.0.53"}},
		Routes:      []HostBridgeRouteConfig{{To: "default", Via: "10.1.0.1"}},
	}
	SetRuntimeConfig(&cfg)
	oldPool, err = m.ensureHostBridgeIPNetwork(&vnet)
	if err != nil || oldPool.Nameservers == nil || oldPool.Nameservers.Addresses == nil ||
		len(*oldPool.Nameservers.Addresses) != 1 || (*oldPool.Nameservers.Addresses)[0] != "10.1.0.53" ||
		oldPool.Routes == nil || len(*oldPool.Routes) != 1 || *(*oldPool.Routes)[0].Via != "10.1.0.1" {
		t.Fatalf("update pool defaults while allocated: pool=%+v, err=%v", oldPool, err)
	}

	cfg.HostBridgeIPAddrStart = "192.168.1.210"
	SetRuntimeConfig(&cfg)
	_, err = m.ensureHostBridgeIPNetwork(&vnet)
	var inUse *db.IPNetworkInUseError
	if !errors.As(err, &inUse) {
		t.Fatalf("range change with allocated IP: %v", err)
	}

	cfg.HostBridgeIPNetAddr = "10.1.0.0/16"
	cfg.HostBridgeIPAddrStart = "10.1.1.10"
	cfg.HostBridgeIPAddrEnd = "10.1.1.250"
	SetRuntimeConfig(&cfg)
	_, err = m.ensureHostBridgeIPNetwork(&vnet)
	if !errors.As(err, &inUse) || len(inUse.Allocations) != 2 {
		t.Fatalf("pool change with allocated IP: %v", err)
	}
	newServerID := uuid.NewString()[:5]
	newNics := []api.NetworkInterface{{Networkname: "host-bridge"}}
	newServer := api.Server{
		Metadata: api.Metadata{Name: "new-hostbridge-test-vm-" + vnetID},
		Spec: api.ServerSpec{
			NetworkInterface: &newNics,
			BootVolume:       &api.Volume{Spec: api.VolSpec{Size: util.IntPtrInt(1)}},
		},
		Status: &api.Status{StatusCode: db.SERVER_PROVISIONING, Status: util.StringPtr(db.ServerStatus[db.SERVER_PROVISIONING])},
	}
	api.SetServerID(&newServer, newServerID)
	if err := database.PutJSON(db.ServerPrefix+"/"+newServerID, newServer); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.DeleteServerById(newServerID); err != nil {
			t.Errorf("delete new server: %v", err)
		}
	})
	if _, err := m.CreateServerManage(newServerID); !errors.As(err, &inUse) {
		t.Fatalf("new VM creation with conflicting pool: %v", err)
	}
	got, err := database.GetServerById(serverID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status == nil || got.Status.StatusCode != db.SERVER_ERROR || got.Status.Message == nil || !strings.Contains(*got.Status.Message, address) {
		t.Fatalf("server status = %+v, want ERROR with allocated IP", got.Status)
	}
	applied, err := database.UpdateServerStatusIfCode(serverID, db.SERVER_PROVISIONING, db.SERVER_RUNNING, "")
	if err != nil || applied {
		t.Fatalf("stale provisioning completion applied=%v, err=%v", applied, err)
	}
	applied, err = database.UpdateServerStatusIfCodeWithConsole(serverID, db.SERVER_STOPPING, db.SERVER_STOPPED, "", "")
	if err != nil || applied {
		t.Fatalf("stale stop completion applied=%v, err=%v", applied, err)
	}
	if err := database.UpdateServerStatus(serverID, db.SERVER_STARTING, ""); err != nil {
		t.Fatal(err)
	}
	applied, err = database.UpdateServerStatusIfCodeWithConsole(serverID, db.SERVER_STARTING, db.SERVER_RUNNING, "", "/dev/pts/1")
	if err != nil || !applied {
		t.Fatalf("normal start completion applied=%v, err=%v", applied, err)
	}
	got, err = database.GetServerById(serverID)
	if err != nil || got.Status.StatusCode != db.SERVER_RUNNING || got.Status.Console == nil || *got.Status.Console != "/dev/pts/1" {
		t.Fatalf("normal start status=%+v, err=%v", got.Status, err)
	}
	stored, err := database.GetIpNetworkById(vnetID, oldPool.Id)
	if err != nil || *stored.AddressMaskLen != "192.168.1.0/24" {
		t.Fatalf("old pool after rejected change = %+v, err=%v", stored, err)
	}

	cfg.HostBridgeIPAddrStart = "invalid"
	SetRuntimeConfig(&cfg)
	if _, err := m.ensureHostBridgeIPNetwork(&vnet); err == nil {
		t.Fatal("invalid configuration unexpectedly accepted")
	}
	stored, err = database.GetIpNetworkById(vnetID, oldPool.Id)
	if err != nil || *stored.AddressMaskLen != "192.168.1.0/24" {
		t.Fatalf("old pool after invalid change = %+v, err=%v", stored, err)
	}

	if err := database.ReleaseIP(vnetID, oldPool.Id, address); err != nil {
		t.Fatal(err)
	}
	if err := database.ReleaseIP(vnetID, oldPool.Id, vip); err != nil {
		t.Fatal(err)
	}
	cfg.HostBridgeIPAddrStart = "10.1.1.10"
	SetRuntimeConfig(&cfg)
	newPool, err := m.ensureHostBridgeIPNetwork(&vnet)
	if err != nil {
		t.Fatalf("change unused pool: %v", err)
	}
	if newPool.Id != oldPool.Id || *newPool.AddressMaskLen != "10.1.0.0/16" {
		t.Fatalf("new pool = %+v", newPool)
	}
	if _, _, err := database.AllocateIPOnNetwork(vnetID, oldPool.Id, "stale-request", oldPool); !errors.Is(err, db.ErrUpdateConflict) {
		t.Fatalf("allocation using old pool: %v", err)
	}
	newAddress, _, err := database.AllocateIPOnNetwork(vnetID, newPool.Id, "new-request", newPool)
	if err != nil || newAddress != "10.1.1.10" {
		t.Fatalf("new allocation = %q, err=%v", newAddress, err)
	}
	t.Cleanup(func() {
		if err := database.ReleaseIP(vnetID, newPool.Id, newAddress); err != nil {
			t.Errorf("release new IP: %v", err)
		}
	})
}

func TestHostBridgeIPNetworkConcurrentAllocationAndChange(t *testing.T) {
	database := newGatewayKeySyncTestDatabase(t)
	for i := 0; i < 10; i++ {
		t.Run(uuid.NewString()[:5], func(t *testing.T) {
			vnetID := uuid.NewString()[:5]
			vnet := api.VirtualNetwork{Metadata: api.Metadata{Name: "host-bridge"}}
			api.SetVirtualNetworkID(&vnet, vnetID)
			if err := database.PutJSON(db.NetworkPrefix+"/"+vnetID, vnet); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := database.DeleteJSON(db.NetworkPrefix + "/" + vnetID); err != nil {
					t.Errorf("delete vnet: %v", err)
				}
			})
			oldSpec := &api.IPNetwork{AddressMaskLen: util.StringPtr("192.168.1.0/24"), StartAddress: util.StringPtr("192.168.1.200"), EndAddress: util.StringPtr("192.168.1.250")}
			id, err := database.InitializeHostBridgeIPNetwork(vnetID, oldSpec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := database.DeleteIpNetworkById(vnetID, id); err != nil {
					t.Errorf("delete pool: %v", err)
				}
			})
			oldPool, err := database.GetIpNetworkById(vnetID, id)
			if err != nil {
				t.Fatal(err)
			}
			newSpec := &api.IPNetwork{AddressMaskLen: util.StringPtr("10.1.0.0/16"), StartAddress: util.StringPtr("10.1.1.10"), EndAddress: util.StringPtr("10.1.1.250")}
			start := make(chan struct{})
			type allocationResult struct {
				address string
				err     error
			}
			allocResult := make(chan allocationResult, 1)
			reconcileResult := make(chan error, 1)
			go func() {
				<-start
				address, _, err := database.AllocateIPOnNetwork(vnetID, id, "vm", oldPool)
				allocResult <- allocationResult{address: address, err: err}
			}()
			go func() {
				<-start
				_, err := database.ReconcileHostBridgeIPNetwork(vnetID, id, newSpec)
				reconcileResult <- err
			}()
			close(start)
			allocation := <-allocResult
			reconcileErr := <-reconcileResult
			if allocation.err == nil {
				t.Cleanup(func() {
					if err := database.ReleaseIP(vnetID, id, allocation.address); err != nil {
						t.Errorf("release IP: %v", err)
					}
				})
				var inUse *db.IPNetworkInUseError
				if !errors.As(reconcileErr, &inUse) {
					t.Fatalf("allocation succeeded but reconciliation returned %v", reconcileErr)
				}
			} else if !errors.Is(allocation.err, db.ErrUpdateConflict) || reconcileErr != nil {
				t.Fatalf("allocation error=%v, reconciliation error=%v", allocation.err, reconcileErr)
			}
			current, err := database.GetIpNetworkById(vnetID, id)
			if err != nil {
				t.Fatal(err)
			}
			if allocation.err == nil && *current.AddressMaskLen != "192.168.1.0/24" {
				t.Fatalf("allocated old IP with new pool: %+v", current)
			}
			if allocation.err != nil && *current.AddressMaskLen != "10.1.0.0/16" {
				t.Fatalf("allocation failed but pool was not changed: %+v", current)
			}
		})
	}
}

func TestHostBridgeIPNetworkConcurrentInitialization(t *testing.T) {
	database := newGatewayKeySyncTestDatabase(t)
	vnetID := uuid.NewString()[:5]
	vnet := api.VirtualNetwork{Metadata: api.Metadata{Name: "host-bridge"}}
	api.SetVirtualNetworkID(&vnet, vnetID)
	if err := database.PutJSON(db.NetworkPrefix+"/"+vnetID, vnet); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := database.DeleteJSON(db.NetworkPrefix + "/" + vnetID); err != nil {
			t.Errorf("delete virtual network: %v", err)
		}
	})
	spec := &api.IPNetwork{AddressMaskLen: util.StringPtr("192.168.1.0/24"), StartAddress: util.StringPtr("192.168.1.200"), EndAddress: util.StringPtr("192.168.1.250")}
	type result struct {
		id  string
		err error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			id, err := database.InitializeHostBridgeIPNetwork(vnetID, spec)
			results <- result{id: id, err: err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.id == "" || first.id != second.id {
		t.Fatalf("concurrent initialization results: %+v, %+v", first, second)
	}
	t.Cleanup(func() {
		if err := database.DeleteIpNetworkById(vnetID, first.id); err != nil {
			t.Errorf("delete IP network: %v", err)
		}
	})
	networks, err := database.GetIpNetworks(vnetID)
	if err != nil || len(networks) != 1 || networks[0].Id != first.id {
		t.Fatalf("networks after initialization: %+v, err=%v", networks, err)
	}
}
