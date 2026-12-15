package controller

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
	"github.com/takara9/marmot/pkg/util"
)

func TestGatewayControllerStateTransitions(t *testing.T) {
	database := newGatewayTestDatabase(t)
	setupGatewayAnsibleTestHooks(t, func(playbookPath, gatewayAddress, privateKeyPath string) error {
		if _, err := os.Stat(playbookPath); err != nil {
			return err
		}
		if strings.TrimSpace(gatewayAddress) == "" || strings.TrimSpace(privateKeyPath) == "" {
			t.Fatalf("ansible runner received empty arguments: gateway=%q key=%q", gatewayAddress, privateKeyPath)
		}
		return nil
	})
	ctrl := &gwController{
		db:            database,
		marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
		deletionDelay: 15 * time.Second,
	}

	_ = mustCreateVirtualNetwork(t, database, "web-servers")
	mustCreateInternalServer(t, database, "server-10", "web-servers", "172.16.10.2")
	createdGateway := mustCreateGateway(t, database, "igw-unit", "web-servers", "192.168.1.110")

	ctrl.reconcileGatewayPending(createdGateway)

	gatewayID := api.GatewayID(createdGateway)
	gatewayAfterPending, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after pending reconcile: %v", err)
	}
	if gatewayAfterPending.Status == nil || gatewayAfterPending.Status.StatusCode != db.GATEWAY_PROVISIONING {
		t.Fatalf("gateway status after pending reconcile = %v, want %d(PROVISIONING)", gatewayAfterPending.Status, db.GATEWAY_PROVISIONING)
	}

	serverID := gatewayManagedServerID(gatewayAfterPending)
	if strings.TrimSpace(serverID) == "" {
		t.Fatalf("gateway managed server id is empty")
	}
	if _, err := database.GetServerById(serverID); err != nil {
		t.Fatalf("GetServerById() failed for managed server %q: %v", serverID, err)
	}

	if err := database.UpdateServerStatus(serverID, db.SERVER_RUNNING, ""); err != nil {
		t.Fatalf("UpdateServerStatus() failed for running transition: %v", err)
	}

	gatewayBeforeProvisioning, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed before provisioning reconcile: %v", err)
	}
	ctrl.reconcileGatewayProvisioning(gatewayBeforeProvisioning)
	gatewayAfterProvisioning, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after provisioning reconcile: %v", err)
	}
	if gatewayAfterProvisioning.Status == nil || gatewayAfterProvisioning.Status.StatusCode != db.GATEWAY_CONFIGURING {
		t.Fatalf("gateway status after provisioning reconcile = %v, want %d(CONFIGURING)", gatewayAfterProvisioning.Status, db.GATEWAY_CONFIGURING)
	}

	ctrl.reconcileGatewayConfiguring(gatewayAfterProvisioning)

	gatewayAfterConfiguring, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after configuring reconcile: %v", err)
	}
	if gatewayAfterConfiguring.Status == nil || gatewayAfterConfiguring.Status.StatusCode != db.GATEWAY_ACTIVE {
		t.Fatalf("gateway status after configuring reconcile = %v, want %d(ACTIVE)", gatewayAfterConfiguring.Status, db.GATEWAY_ACTIVE)
	}
	if gatewayAfterConfiguring.Status.Message != nil && strings.TrimSpace(*gatewayAfterConfiguring.Status.Message) != "" {
		t.Fatalf("gateway message after configuring reconcile = %q, want empty", *gatewayAfterConfiguring.Status.Message)
	}
}

func TestGatewayControllerLoopIntegration_CreateToActive(t *testing.T) {
	database := newGatewayTestDatabase(t)
	setupGatewayAnsibleTestHooks(t, func(playbookPath, gatewayAddress, privateKeyPath string) error {
		if _, err := os.Stat(playbookPath); err != nil {
			return err
		}
		return nil
	})
	ctrl := &gwController{
		db:            database,
		marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
		deletionDelay: 15 * time.Second,
	}

	_ = mustCreateVirtualNetwork(t, database, "web-servers")
	mustCreateInternalServer(t, database, "server-10", "web-servers", "172.16.10.2")
	createdGateway := mustCreateGateway(t, database, "igw-int", "web-servers", "192.168.1.111")
	gatewayID := api.GatewayID(createdGateway)

	ctrl.gatewayControllerLoop()

	gatewayAfterFirstLoop, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after first loop: %v", err)
	}
	if gatewayAfterFirstLoop.Status == nil || gatewayAfterFirstLoop.Status.StatusCode != db.GATEWAY_PROVISIONING {
		t.Fatalf("gateway status after first loop = %v, want %d(PROVISIONING)", gatewayAfterFirstLoop.Status, db.GATEWAY_PROVISIONING)
	}

	serverID := gatewayManagedServerID(gatewayAfterFirstLoop)
	if strings.TrimSpace(serverID) == "" {
		t.Fatalf("gateway managed server id is empty after first loop")
	}

	if err := database.UpdateServerStatus(serverID, db.SERVER_RUNNING, ""); err != nil {
		t.Fatalf("UpdateServerStatus() failed for running transition: %v", err)
	}
	ctrl.gatewayControllerLoop()

	gatewayAfterSecondLoop, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after second loop: %v", err)
	}
	if gatewayAfterSecondLoop.Status == nil || gatewayAfterSecondLoop.Status.StatusCode != db.GATEWAY_CONFIGURING {
		t.Fatalf("gateway status after second loop = %v, want %d(CONFIGURING)", gatewayAfterSecondLoop.Status, db.GATEWAY_CONFIGURING)
	}

	ctrl.gatewayControllerLoop()

	gatewayAfterThirdLoop, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after third loop: %v", err)
	}
	if gatewayAfterThirdLoop.Status == nil || gatewayAfterThirdLoop.Status.StatusCode != db.GATEWAY_ACTIVE {
		t.Fatalf("gateway status after third loop = %v, want %d(ACTIVE)", gatewayAfterThirdLoop.Status, db.GATEWAY_ACTIVE)
	}
	if gatewayAfterThirdLoop.Status.Message != nil && strings.TrimSpace(*gatewayAfterThirdLoop.Status.Message) != "" {
		t.Fatalf("gateway message after third loop = %q, want empty", *gatewayAfterThirdLoop.Status.Message)
	}
}

func TestGatewayControllerConfigRetryExceeded(t *testing.T) {
	database := newGatewayTestDatabase(t)
	setupGatewayAnsibleTestHooks(t, func(playbookPath, gatewayAddress, privateKeyPath string) error {
		return fmt.Errorf("simulated ansible failure")
	})
	ctrl := &gwController{
		db:            database,
		marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
		deletionDelay: 15 * time.Second,
	}

	_ = mustCreateVirtualNetwork(t, database, "web-servers")
	mustCreateInternalServer(t, database, "server-10", "web-servers", "172.16.10.2")
	createdGateway := mustCreateGateway(t, database, "igw-retry", "web-servers", "192.168.1.112")
	gatewayID := api.GatewayID(createdGateway)

	ctrl.reconcileGatewayPending(createdGateway)
	gatewayAfterPending, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after pending reconcile: %v", err)
	}
	serverID := gatewayManagedServerID(gatewayAfterPending)
	if err := database.UpdateServerStatus(serverID, db.SERVER_RUNNING, ""); err != nil {
		t.Fatalf("UpdateServerStatus() failed for running transition: %v", err)
	}
	ctrl.reconcileGatewayProvisioning(gatewayAfterPending)

	for i := 0; i < gatewayAnsibleMaxRetryCount; i++ {
		gateway, err := database.GetGatewayById(gatewayID)
		if err != nil {
			t.Fatalf("GetGatewayById() failed in retry loop: %v", err)
		}
		ctrl.reconcileGatewayConfiguring(gateway)
	}

	failedGateway, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after retry exhaustion: %v", err)
	}
	if failedGateway.Status == nil || failedGateway.Status.StatusCode != db.GATEWAY_FAILED {
		t.Fatalf("gateway status after retry exhaustion = %v, want %d(FAILED)", failedGateway.Status, db.GATEWAY_FAILED)
	}
	if failedGateway.Metadata.Labels == nil {
		t.Fatalf("gateway labels missing after retry exhaustion")
	}
	if got := db.GetGatewayAnsibleRetries(*failedGateway.Metadata.Labels); got != gatewayAnsibleMaxRetryCount {
		t.Fatalf("ansible retries = %d, want %d", got, gatewayAnsibleMaxRetryCount)
	}
}

// TestGatewayConfiguringWaitsForSSHReadiness は、SSH未応答の間はansibleRetriesを消費せず
// CONFIGURINGで待機し、readiness timeout経過後は通常のリトライ経路へ移ることを確認する。
func TestGatewayConfiguringWaitsForSSHReadiness(t *testing.T) {
	database := newGatewayTestDatabase(t)

	playbookCalls := 0
	setupGatewayAnsibleTestHooks(t, func(playbookPath, gatewayAddress, privateKeyPath string) error {
		playbookCalls++
		return nil
	})

	reachable := false
	oldProbe := isGatewaySSHReachable
	isGatewaySSHReachable = func(string) bool { return reachable }
	t.Cleanup(func() { isGatewaySSHReachable = oldProbe })

	ctrl := &gwController{
		db:            database,
		marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
		deletionDelay: 15 * time.Second,
	}

	_ = mustCreateVirtualNetwork(t, database, "web-servers")
	mustCreateInternalServer(t, database, "server-10", "web-servers", "172.16.10.2")
	createdGateway := mustCreateGateway(t, database, "igw-readiness", "web-servers", "192.168.1.120")
	gatewayID := api.GatewayID(createdGateway)

	ctrl.reconcileGatewayPending(createdGateway)
	afterPending, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after pending reconcile: %v", err)
	}
	serverID := gatewayManagedServerID(afterPending)
	if err := database.UpdateServerStatus(serverID, db.SERVER_RUNNING, ""); err != nil {
		t.Fatalf("UpdateServerStatus() failed for running transition: %v", err)
	}
	ctrl.reconcileGatewayProvisioning(afterPending)
	afterProvisioning, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after provisioning reconcile: %v", err)
	}
	if afterProvisioning.Status == nil || afterProvisioning.Status.StatusCode != db.GATEWAY_CONFIGURING {
		t.Fatalf("gateway status after provisioning reconcile = %v, want %d(CONFIGURING)", afterProvisioning.Status, db.GATEWAY_CONFIGURING)
	}

	// SSH not reachable yet: must stay in CONFIGURING without running ansible or consuming retries.
	ctrl.reconcileGatewayConfiguring(afterProvisioning)
	afterFirstWait, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after first readiness wait: %v", err)
	}
	if afterFirstWait.Status == nil || afterFirstWait.Status.StatusCode != db.GATEWAY_CONFIGURING {
		t.Fatalf("gateway status after first readiness wait = %v, want %d(CONFIGURING)", afterFirstWait.Status, db.GATEWAY_CONFIGURING)
	}
	if playbookCalls != 0 {
		t.Fatalf("playbookCalls = %d, want 0 while SSH is not reachable", playbookCalls)
	}
	if got := db.GetGatewayAnsibleRetries(*afterFirstWait.Metadata.Labels); got != 0 {
		t.Fatalf("ansibleRetries = %d, want 0 while waiting for SSH readiness", got)
	}
	if _, hasSince := db.GetGatewayConfiguringSince(*afterFirstWait.Metadata.Labels); !hasSince {
		t.Fatalf("configuringSince label was not recorded")
	}

	// Simulate the readiness grace period having elapsed.
	if err := ctrl.updateGatewayLabels(gatewayID, func(labels map[string]interface{}) {
		db.SetGatewayConfiguringSince(labels, time.Now().Add(-2*gatewaySSHReadinessTimeout))
	}); err != nil {
		t.Fatalf("updateGatewayLabels() failed to backdate configuringSince: %v", err)
	}
	afterBackdate, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after backdating configuringSince: %v", err)
	}
	ctrl.reconcileGatewayConfiguring(afterBackdate)
	afterTimeout, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after readiness timeout: %v", err)
	}
	if playbookCalls != 0 {
		t.Fatalf("playbookCalls = %d, want 0 after readiness timeout without ansible attempt", playbookCalls)
	}
	if got := db.GetGatewayAnsibleRetries(*afterTimeout.Metadata.Labels); got != 1 {
		t.Fatalf("ansibleRetries = %d, want 1 after readiness timeout falls back to retry accounting", got)
	}
	if afterTimeout.Status == nil || afterTimeout.Status.StatusCode != db.GATEWAY_CONFIGURING {
		t.Fatalf("gateway status after readiness timeout = %v, want %d(CONFIGURING)", afterTimeout.Status, db.GATEWAY_CONFIGURING)
	}

	// Once SSH becomes reachable, ansible must run and the gateway must become ACTIVE.
	reachable = true
	ctrl.reconcileGatewayConfiguring(afterTimeout)
	afterActive, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after readiness success: %v", err)
	}
	if afterActive.Status == nil || afterActive.Status.StatusCode != db.GATEWAY_ACTIVE {
		t.Fatalf("gateway status after readiness success = %v, want %d(ACTIVE)", afterActive.Status, db.GATEWAY_ACTIVE)
	}
	if playbookCalls != 1 {
		t.Fatalf("playbookCalls = %d, want 1 after SSH becomes reachable", playbookCalls)
	}
	if afterActive.Metadata.Labels != nil {
		if _, hasSince := db.GetGatewayConfiguringSince(*afterActive.Metadata.Labels); hasSince {
			t.Fatalf("configuringSince label should be cleared once ACTIVE")
		}
	}
}

func TestGatewayConfiguringResetsSSHReadinessWhenManagedServerRecreated(t *testing.T) {
	database := newGatewayTestDatabase(t)

	playbookCalls := 0
	setupGatewayAnsibleTestHooks(t, func(playbookPath, gatewayAddress, privateKeyPath string) error {
		playbookCalls++
		return nil
	})

	reachable := false
	oldProbe := isGatewaySSHReachable
	isGatewaySSHReachable = func(string) bool { return reachable }
	t.Cleanup(func() { isGatewaySSHReachable = oldProbe })

	ctrl := &gwController{
		db:            database,
		marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
		deletionDelay: 15 * time.Second,
	}

	_ = mustCreateVirtualNetwork(t, database, "web-servers")
	mustCreateInternalServer(t, database, "server-10", "web-servers", "172.16.10.2")
	createdGateway := mustCreateGateway(t, database, "igw-recreate", "web-servers", "192.168.1.121")
	gatewayID := api.GatewayID(createdGateway)

	ctrl.reconcileGatewayPending(createdGateway)
	afterPending, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after pending reconcile: %v", err)
	}
	oldServerID := gatewayManagedServerID(afterPending)
	if err := database.UpdateServerStatus(oldServerID, db.SERVER_RUNNING, ""); err != nil {
		t.Fatalf("UpdateServerStatus() failed for first running transition: %v", err)
	}
	ctrl.reconcileGatewayProvisioning(afterPending)
	afterProvisioning, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after provisioning reconcile: %v", err)
	}

	ctrl.reconcileGatewayConfiguring(afterProvisioning)
	afterFirstWait, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after first readiness wait: %v", err)
	}
	if afterFirstWait.Status == nil || afterFirstWait.Status.StatusCode != db.GATEWAY_CONFIGURING {
		t.Fatalf("gateway status after first readiness wait = %v, want %d(CONFIGURING)", afterFirstWait.Status, db.GATEWAY_CONFIGURING)
	}
	if _, hasSince := db.GetGatewayConfiguringSince(*afterFirstWait.Metadata.Labels); !hasSince {
		t.Fatalf("configuringSince label was not recorded before managed server recreation")
	}
	if err := ctrl.updateGatewayLabels(gatewayID, func(labels map[string]interface{}) {
		db.SetGatewayConfiguringSince(labels, time.Now().Add(-2*gatewaySSHReadinessTimeout))
	}); err != nil {
		t.Fatalf("updateGatewayLabels() failed to backdate configuringSince: %v", err)
	}

	if err := database.DeleteServerById(oldServerID); err != nil {
		t.Fatalf("DeleteServerById() failed for old managed server: %v", err)
	}
	newServerID, err := ctrl.ensureGatewayServerEntry(afterFirstWait)
	if err != nil {
		t.Fatalf("ensureGatewayServerEntry() failed for replacement managed server: %v", err)
	}
	if newServerID == oldServerID {
		t.Fatalf("managed server id was not replaced: old=%q new=%q", oldServerID, newServerID)
	}
	if err := ctrl.ensureGatewayManagedServerLabel(gatewayID, newServerID); err != nil {
		t.Fatalf("ensureGatewayManagedServerLabel() failed for replacement managed server: %v", err)
	}
	afterReassign, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after reassigning managed server: %v", err)
	}
	if afterReassign.Metadata.Labels != nil {
		if _, hasSince := db.GetGatewayConfiguringSince(*afterReassign.Metadata.Labels); hasSince {
			t.Fatalf("configuringSince label should stay cleared after assigning a replacement server")
		}
	}

	if err := database.UpdateServerStatus(newServerID, db.SERVER_RUNNING, ""); err != nil {
		t.Fatalf("UpdateServerStatus() failed for replacement running transition: %v", err)
	}
	ctrl.reconcileGatewayConfiguring(afterReassign)
	afterReplacementWait, err := database.GetGatewayById(gatewayID)
	if err != nil {
		t.Fatalf("GetGatewayById() failed after replacement readiness wait: %v", err)
	}
	if afterReplacementWait.Status == nil || afterReplacementWait.Status.StatusCode != db.GATEWAY_CONFIGURING {
		t.Fatalf("gateway status after replacement readiness wait = %v, want %d(CONFIGURING)", afterReplacementWait.Status, db.GATEWAY_CONFIGURING)
	}
	if playbookCalls != 0 {
		t.Fatalf("playbookCalls = %d, want 0 while replacement SSH is not reachable", playbookCalls)
	}
	if got := db.GetGatewayAnsibleRetries(*afterReplacementWait.Metadata.Labels); got != 0 {
		t.Fatalf("ansibleRetries = %d, want 0 while replacement gateway is waiting for SSH readiness", got)
	}
	if _, hasSince := db.GetGatewayConfiguringSince(*afterReplacementWait.Metadata.Labels); !hasSince {
		t.Fatalf("configuringSince label was not re-recorded for the replacement server")
	}
}

func TestGatewayControllerDeletesGatewayWhenInternalServerMissing(t *testing.T) {
	database := newGatewayTestDatabase(t)
	setupGatewayAnsibleTestHooks(t, func(playbookPath, gatewayAddress, privateKeyPath string) error {
		return nil
	})
	ctrl := &gwController{
		db:            database,
		marmot:        &marmotd.Marmot{NodeName: "hvc", Db: database},
		deletionDelay: 15 * time.Second,
	}

	_ = mustCreateVirtualNetwork(t, database, "web-servers")
	internalServer := mustCreateInternalServer(t, database, "server-10", "web-servers", "172.16.10.2")
	createdGateway := mustCreateGateway(t, database, "igw-missing-target", "web-servers", "192.168.1.113")

	ctrl.reconcileGatewayPending(createdGateway)

	if err := database.DeleteServerById(api.ServerID(internalServer)); err != nil {
		t.Fatalf("DeleteServerById() failed for internal server: %v", err)
	}

	ctrl.gatewayControllerLoop()

	_, err := database.GetGatewayById(api.GatewayID(createdGateway))
	if !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("GetGatewayById() error = %v, want ErrNotFound", err)
	}
}

// testingT は *testing.T と Ginkgo の GinkgoT() の両方を受け取れるテストヘルパー用の最小インターフェース。
type testingT interface {
	Helper()
	Fatalf(format string, args ...any)
	Skip(args ...any)
	Skipf(format string, args ...any)
	Cleanup(func())
}

func mustCreateVirtualNetwork(t testingT, database *db.Database, name string) api.VirtualNetwork {
	t.Helper()
	vnet, err := database.CreateVirtualNetwork(api.VirtualNetwork{
		ApiVersion: "v1",
		Kind:       "VirtualNetwork",
		Metadata: api.Metadata{
			Name: name,
		},
		Spec: api.VirtualNetworkSpec{},
	})
	if err != nil {
		t.Fatalf("CreateVirtualNetwork() failed: %v", err)
	}
	return vnet
}

func mustCreateGateway(t *testing.T, database *db.Database, name, internalNetwork, publicIP string) api.Gateway {
	t.Helper()
	gateway, err := database.CreateGateway(api.Gateway{
		ApiVersion: "v1",
		Kind:       "Gateway",
		Metadata: api.Metadata{
			Name:     name,
			NodeName: util.StringPtr("hvc"),
		},
		Spec: api.GatewaySpec{
			BindPublicIpAddress:    publicIP,
			InternalServerName:     "server-10",
			InternalVirtualNetwork: internalNetwork,
			ServerPorts:            []string{"80/tcp"},
		},
	})
	if err != nil {
		t.Fatalf("CreateGateway() failed: %v", err)
	}
	if strings.TrimSpace(api.GatewayID(gateway)) == "" {
		t.Fatalf("CreateGateway() returned empty gateway id")
	}
	return gateway
}

func mustCreateInternalServer(t *testing.T, database *db.Database, name, networkName, ipAddress string) api.Server {
	t.Helper()
	server, err := database.MakeServerEntry(api.Server{
		ApiVersion: "v1",
		Kind:       "Server",
		Metadata: api.Metadata{
			Name:     name,
			NodeName: util.StringPtr("hvc"),
		},
		Spec: api.ServerSpec{
			NetworkInterface: &[]api.NetworkInterface{{
				Networkname: networkName,
				Address:     util.StringPtr(ipAddress),
			}},
		},
	})
	if err != nil {
		t.Fatalf("MakeServerEntry() failed for internal server: %v", err)
	}
	if err := database.UpdateServerStatus(api.ServerID(server), db.SERVER_RUNNING, ""); err != nil {
		t.Fatalf("UpdateServerStatus() failed for running transition: %v", err)
	}
	return server
}

func setupGatewayAnsibleTestHooks(t *testing.T, runner func(playbookPath, gatewayAddress, privateKeyPath string) error) {
	t.Helper()
	oldRunner := runGatewayPlaybook
	oldDir := gatewayPlaybookDir
	oldKey := gatewayPrivateKeyPath
	oldProbe := isGatewaySSHReachable

	tempDir := t.TempDir()
	keyPath := filepath.Join(tempDir, "private.key")
	if err := os.WriteFile(keyPath, []byte("dummy-private-key"), 0o600); err != nil {
		t.Fatalf("WriteFile() failed for test private key: %v", err)
	}

	runGatewayPlaybook = runner
	gatewayPlaybookDir = filepath.Join(tempDir, "playbooks")
	gatewayPrivateKeyPath = keyPath
	// SSH到達性は別テスト(TestGatewayConfiguringWaitsForSSHReadiness)で個別に検証するため、
	// 既存のシナリオでは常に到達済み扱いにしてゲートをバイパスする。
	isGatewaySSHReachable = func(string) bool { return true }

	t.Cleanup(func() {
		runGatewayPlaybook = oldRunner
		gatewayPlaybookDir = oldDir
		gatewayPrivateKeyPath = oldKey
		isGatewaySSHReachable = oldProbe
	})
}

func newGatewayTestDatabase(t testingT) *db.Database {
	t.Helper()
	endpoint := strings.TrimSpace(os.Getenv("MARMOT_TEST_ETCD_ENDPOINT"))
	if endpoint == "" {
		endpoint = startGatewayTestEtcdContainer(t)
	}

	database, err := db.NewDatabase(endpoint)
	if err != nil {
		t.Fatalf("NewDatabase(%q) failed: %v", endpoint, err)
	}
	t.Cleanup(func() {
		_ = database.Close()
	})

	return database
}

func startGatewayTestEtcdContainer(t testingT) string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker command not found; set MARMOT_TEST_ETCD_ENDPOINT to run gateway controller tests without docker")
	}

	port := getFreeTCPPort(t)
	portMapping := fmt.Sprintf("%d:2379", port)
	cmd := exec.Command("docker", "run", "-d", "--rm", "-p", portMapping, "ghcr.io/takara9/etcd:3.6.5")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Skipf("failed to start etcd test container: %v, output=%s", err, strings.TrimSpace(string(out)))
	}
	containerID := strings.TrimSpace(string(out))
	if len(containerID) > 12 {
		containerID = containerID[:12]
	}
	t.Cleanup(func() {
		stopCmd := exec.Command("docker", "stop", containerID)
		_, _ = stopCmd.CombinedOutput()
	})

	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		database, err := db.NewDatabase(endpoint)
		if err == nil {
			_ = database.Close()
			return endpoint
		}
		time.Sleep(300 * time.Millisecond)
	}

	t.Fatalf("timed out waiting for etcd container at %s", endpoint)
	return ""
}

func getFreeTCPPort(t testingT) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen() failed while reserving test port: %v", err)
	}
	defer func() {
		_ = listener.Close()
	}()
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address is not TCP")
	}
	return addr.Port
}

func TestFirstHostAddressFromCIDR(t *testing.T) {
	t.Run("ipv4", func(t *testing.T) {
		got, err := firstHostAddressFromCIDR("172.16.30.0/24")
		if err != nil {
			t.Fatalf("firstHostAddressFromCIDR() failed: %v", err)
		}
		if got != "172.16.30.1" {
			t.Fatalf("firstHostAddressFromCIDR() = %q, want %q", got, "172.16.30.1")
		}
	})

	t.Run("ipv6 rejected", func(t *testing.T) {
		if _, err := firstHostAddressFromCIDR("2001:db8::/64"); err == nil {
			t.Fatalf("firstHostAddressFromCIDR() expected error for IPv6 CIDR")
		}
	})
}
