GO=go

.PHONY: test-alb
test-alb:
	$(GO) test . -run 'LoadBalancer|TestController' -ginkgo.focus='[Aa]pplicationLoadBalancer' -v -race -count=1 -ginkgo.v -coverprofile cover-alb.out
	chown ubuntu:ubuntu cover-alb.out

.PHONY: test-alb-ansible
test-alb-ansible:
	$(GO) test . -run 'TestController' -ginkgo.focus='buildApplicationLoadBalancerHAProxyConfig|desiredApplicationLoadBalancerConfigHash|decodeApplicationLoadBalancerAgentState|isRetryableApplicationLoadBalancerPendingError' -v -race -count=1 -ginkgo.v

.PHONY: test-nlb
test-nlb:
	$(GO) test . -run 'NetworkLoadBalancer|TestController' -ginkgo.focus='NetworkLoadBalancer' -v -race -count=1 -ginkgo.v -coverprofile cover-nlb.out
	chown ubuntu:ubuntu cover-nlb.out

.PHONY: test-vpn
test-vpn:
	$(GO) test . -run 'VpnGateway|TestController' -ginkgo.focus='VpnGateway' -v -race -count=1 -ginkgo.v -coverprofile cover-vpn.out
	chown ubuntu:ubuntu cover-vpn.out

.PHONY: test-gateway
test-gateway:
	$(GO) test . -run 'Gateway|TestController' -ginkgo.focus='InternetGateway コントローラー' -v -race -count=1 -ginkgo.v -coverprofile cover-gateway.out
	chown ubuntu:ubuntu cover-gateway.out

.PHONY: test-gateway-controller
test-gateway-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='InternetGateway コントローラー 状態遷移・Ansible 設定' -v -race -count=1 -ginkgo.v

.PHONY: test-gateway-ansible
test-gateway-ansible:
	$(GO) test . -run 'TestController' -ginkgo.focus='InternetGateway コントローラー Ansible 連携' -v -race -count=1 -ginkgo.v

.PHONY: test-ansible-playbook-log
test-ansible-playbook-log:
	$(GO) test . -run 'TestController' -ginkgo.focus='Ansible プレイブックのログ' -v -race -count=1 -ginkgo.v

.PHONY: test-cluster-controller
test-cluster-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='クラスターコントローラー' -v -race -count=1 -ginkgo.v

.PHONY: test-cluster-health
test-cluster-health:
	$(GO) test . -run 'TestController' -ginkgo.focus='クラスターヘルス判定' -v -race -count=1 -ginkgo.v

.PHONY: test-image-controller
test-image-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='retryOrphanedFollowerSync|downloadImageFromHeadWithContext' -v -race -count=1 -ginkgo.v

.PHONY: test-image-scheduler-watch
test-image-scheduler-watch:
	$(GO) test . -run 'TestController' -ginkgo.focus='イメージとスケジューラーコントローラーの watch' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-ceph-cleanup
test-ke-ceph-cleanup:
	$(GO) test . -run 'TestController' -ginkgo.focus='removeKubernetesEngineCephRBDImages|parseKubernetesEngineCephRBDVolumes' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-cloudprovider-provision
test-ke-cloudprovider-provision:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngine クラウドプロバイダー provision' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-cloudprovider-rbac
test-ke-cloudprovider-rbac:
	$(GO) test . -run 'TestController' -ginkgo.focus='kubernetesEngineCloudControllerManagerRBACManifests' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-cloudprovider-systemd
test-ke-cloudprovider-systemd:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngineCloudControllerManagerUnit' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-cluster-dns
test-ke-cluster-dns:
	$(GO) test . -run 'TestController' -ginkgo.focus='kubernetesEngineClusterDNSManifests' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-cni-cilium
test-ke-cni-cilium:
	$(GO) test . -run 'TestController' -ginkgo.focus='kubernetesEngineCiliumManifestFiles |splitKubernetesEngineYAMLDocuments |applyKubernetesEngineManifestObject (対応していない|空行やコメント|metadata.name がない)' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-control-plane-assets
test-ke-control-plane-assets:
	$(GO) test . -run 'TestController' -ginkgo.focus='EnsureKubernetesEngineControlPlaneAssets' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-control-plane-binary
test-ke-control-plane-binary:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesControlPlaneBinaries' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-control-plane-deprovision
test-ke-control-plane-deprovision:
	$(GO) test . -run 'TestController' -ginkgo.focus='DeprovisionKubernetesEngineControlPlane' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-control-plane-network
test-ke-control-plane-network:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngineControlPlaneNetwork|DialInKubernetesEngineNetworkNamespace' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-control-plane-nat
test-ke-control-plane-nat:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngineControlPlaneNAT' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-control-plane-systemd
test-ke-control-plane-systemd:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngineControlPlaneUnits' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-controller
test-ke-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='isKubernetesEngineInGracePeriod|KubernetesEngine コントローラー reconcile' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-csi-ceph
test-ke-csi-ceph:
	$(GO) test . -run 'TestController' -ginkgo.focus='kubernetesEngineRenderCephCSIConfigMap|kubernetesEngineSetYAMLScalar|kubernetesEngineSetYAMLSecretValues|prepareKubernetesEngineCephCSIManifests|removeKubernetesEngineCephCSIManifests|kubernetesEngineCephCSIClusterManifestsDir' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-etcd-binary
test-ke-etcd-binary:
	$(GO) test . -run 'TestController' -ginkgo.focus='EtcdBinary' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-etcd-ports
test-ke-etcd-ports:
	$(GO) test . -run 'TestController' -ginkgo.focus='parsePortFromEndpoint|AllocateKubernetesEngineEtcdPorts' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-etcd-systemd
test-ke-etcd-systemd:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngineEtcdUnit' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-loadbalancer
test-ke-loadbalancer:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngineLoadBalancer' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-lb-vip-cleanup
test-ke-lb-vip-cleanup:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngine ロードバランサーの VIP 解放' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-metrics-server
test-ke-metrics-server:
	$(GO) test . -run 'TestController' -ginkgo.focus='EnsureKubernetesEngineMetricsServer' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-network-lifecycle
test-ke-network-lifecycle:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngine コントローラー ネットワーク・ライフサイクル' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-node
test-ke-node:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngineNode ' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-node-mtu-fix
test-ke-node-mtu-fix:
	$(GO) test . -run 'TestController' -ginkgo.focus='kubernetesEngineNodeMTUFixScript' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-node-ssh
test-ke-node-ssh:
	$(GO) test . -run 'TestController' -ginkgo.focus='dialKubernetesEngineNodeSSH|runKubernetesEngineNodeProvisionSteps|kubernetesEnginePodNetworkNATScript|applyKubernetesEngineNodeRoutes' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-node-ssh-timeout
test-ke-node-ssh-timeout:
	$(GO) test . -run 'TestController' -ginkgo.focus='kubernetesEngineNodeSSHRunner timeout' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-owner-guard
test-ke-owner-guard:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngine 所有ホストのガード' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-pki
test-ke-pki:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngineCA |IssueKubernetesEngineCertificate|withKubernetesEnginePkiLock|KubernetesEnginePkiDirLayout' -v -race -count=1 -ginkgo.v

.PHONY: test-ke-running-recovery
test-ke-running-recovery:
	$(GO) test . -run 'TestController' -ginkgo.focus='KubernetesEngine RUNNING 状態の自動復旧' -v -race -count=1 -ginkgo.v

# KubernetesEngine VM E2E テストは、最大 50 分かかるため、CIへの組み込みは別途検討する。
.PHONY: test-ke-vm-e2e
test-ke-vm-e2e:
	MARMOT_RUN_MKE_VM_E2E=1 $(GO) test -v . -run '^TestController$$' -ginkgo.focus='KubernetesEngine VM E2E' -ginkgo.v -ginkgo.fail-fast -ginkgo.show-node-events -count=1 -timeout 50m

.PHONY: test-network-delete-dependency
test-network-delete-dependency:
	$(GO) test . -run 'TestController' -ginkgo.focus='collectNetworkDeleteDependencies' -v -race -count=1 -ginkgo.v

.PHONY: test-network-management-head
test-network-management-head:
	$(GO) test . -run 'TestController' -ginkgo.focus='managementHeadToHandOver' -v -race -count=1 -ginkgo.v

.PHONY: test-network-topology
test-network-topology:
	$(GO) test . -run 'TestController' -ginkgo.focus='isGeneveOverlay|collectClusterMemberNodes|clusterMemberSignature' -v -race -count=1 -ginkgo.v

.PHONY: test-network-controller
test-network-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='ネットワークコントローラーの' -v -race -count=1 -ginkgo.v

.PHONY: test-nlb-ansible
test-nlb-ansible:
	$(GO) test . -run 'TestController' -ginkgo.focus='NetworkLoadBalancer Ansible プレイブックテンプレート' -v -race -count=1 -ginkgo.v

.PHONY: test-nlb-controller
test-nlb-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='NetworkLoadBalancer コントローラー' -v -race -count=1 -ginkgo.v

.PHONY: test-network-unknown
test-network-unknown:
	$(GO) test . -run 'TestController' -ginkgo.focus='judgeUnknownHeadNetworkRecovery' -v -race -count=1 -ginkgo.v

.PHONY: test-scheduler-controller
test-scheduler-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='clusterHasNode|nodesMatchingCPUModel|selectLeastLoadedNode|buildNodeLoads|activeNodeNames' -v -race -count=1 -ginkgo.v

.PHONY: test-server-controller
test-server-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='サーバーコントローラーの' -v -race -count=1 -ginkgo.v

.PHONY: test-status-update
test-status-update:
	$(GO) test . -run 'TestController' -ginkgo.focus='logStatusUpdateError' -v -race -count=1 -ginkgo.v

.PHONY: test-unknown-backend
test-unknown-backend:
	$(GO) test . -run 'TestController' -ginkgo.focus='backendServerIsUnknown|decideUnknownBackendRecovery' -v -race -count=1 -ginkgo.v

.PHONY: test-volume-controller
test-volume-controller:
	$(GO) test . -run 'TestController' -ginkgo.focus='ボリュームコントローラーの' -v -race -count=1 -ginkgo.v

# CI の package-controller ジョブから実行する、追加分のターゲットをまとめて順に実行する。
# test-alb / test-nlb / test-vpn / test-gateway に含まれる test-alb-ansible / test-nlb-ansible / test-nlb-controller /
# test-gateway-controller / test-gateway-ansible は、二重実行を避けるため含めない。
# test-ke-vm-e2e は実機（docker・libvirt）が必要で長時間かかるため含めない（mke-vm-e2e ジョブで実行する）。
.PHONY: test-ci
test-ci: \
	test-alb \
	test-nlb \
	test-vpn \
	test-gateway \
	test-ansible-playbook-log \
	test-cluster-controller \
	test-cluster-health \
	test-image-controller \
	test-image-scheduler-watch \
	test-ke-ceph-cleanup \
	test-ke-cloudprovider-provision \
	test-ke-cloudprovider-rbac \
	test-ke-cloudprovider-systemd \
	test-ke-cluster-dns \
	test-ke-cni-cilium \
	test-ke-control-plane-assets \
	test-ke-control-plane-binary \
	test-ke-control-plane-deprovision \
	test-ke-control-plane-network \
	test-ke-control-plane-nat \
	test-ke-control-plane-systemd \
	test-ke-controller \
	test-ke-csi-ceph \
	test-ke-etcd-binary \
	test-ke-etcd-ports \
	test-ke-etcd-systemd \
	test-ke-loadbalancer \
	test-ke-lb-vip-cleanup \
	test-ke-metrics-server \
	test-ke-network-lifecycle \
	test-ke-node \
	test-ke-node-mtu-fix \
	test-ke-node-ssh \
	test-ke-node-ssh-timeout \
	test-ke-owner-guard \
	test-ke-pki \
	test-ke-running-recovery \
	test-network-delete-dependency \
	test-network-management-head \
	test-network-topology \
	test-network-controller \
	test-network-unknown \
	test-scheduler-controller \
	test-server-controller \
	test-status-update \
	test-unknown-backend \
	test-volume-controller

