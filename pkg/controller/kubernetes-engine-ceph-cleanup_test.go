package controller

import (
	"errors"
	"time"

	"github.com/takara9/marmot/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("removeKubernetesEngineCephRBDImages", func() {
	BeforeEach(func() {
		// 差し替える関数変数を退避し、テスト終了時に元へ戻す
		oldList := listKubernetesEngineCephRBDVolumesFn
		oldDelete := deleteKubernetesEnginePersistentVolumeClaimFn
		oldPods := listKubernetesEnginePodsUsingPVCFn
		oldForceDelete := forceDeleteKubernetesEnginePodFn
		oldResolve := resolveKubernetesEngineTopLevelControllerFn
		oldDeleteController := deleteKubernetesEngineControllerFn
		oldSleep := kubernetesEngineCephRBDDeleteWaitSleepFn
		DeferCleanup(func() {
			listKubernetesEngineCephRBDVolumesFn = oldList
			deleteKubernetesEnginePersistentVolumeClaimFn = oldDelete
			listKubernetesEnginePodsUsingPVCFn = oldPods
			forceDeleteKubernetesEnginePodFn = oldForceDelete
			resolveKubernetesEngineTopLevelControllerFn = oldResolve
			deleteKubernetesEngineControllerFn = oldDeleteController
			kubernetesEngineCephRBDDeleteWaitSleepFn = oldSleep
		})

		// 既定では、外部の kubectl 等を呼ばず、待機もしない
		kubernetesEngineCephRBDDeleteWaitSleepFn = func(time.Duration) {}
		listKubernetesEnginePodsUsingPVCFn = func(_ api.KubernetesEngine, _, _ string) ([]kubernetesEngineMountingPod, error) {
			return nil, nil
		}
		forceDeleteKubernetesEnginePodFn = func(_ api.KubernetesEngine, _, _ string) error {
			return nil
		}
		resolveKubernetesEngineTopLevelControllerFn = func(_ api.KubernetesEngine, _ string, owner kubernetesEnginePodOwnerRef) (kubernetesEnginePodOwnerRef, error) {
			return owner, nil
		}
		deleteKubernetesEngineControllerFn = func(_ api.KubernetesEngine, _ string, _ kubernetesEnginePodOwnerRef) error {
			return nil
		}
	})

	// 1回目の一覧取得では refs を返し、2回目以降は空を返す。
	// （PVC 削除後に Ceph-CSI が PV を消し終えた状態を模擬する）
	listVolumesOnceThenEmpty := func(refs ...kubernetesEngineCephRBDVolumeRef) {
		listCalls := 0
		listKubernetesEngineCephRBDVolumesFn = func(_ api.KubernetesEngine) ([]kubernetesEngineCephRBDVolumeRef, error) {
			listCalls++
			if listCalls == 1 {
				return refs, nil
			}
			return nil, nil
		}
	}

	// RBD-backed PVC をすべて削除要求し、個々の削除失敗はエラーとして集約されるが
	// 処理自体は継続する（ベストエフォート）ことを確認する。
	// 削除要求に成功した PVC については、PV の消失をポーリングで確認する。
	It("個々の PVC の削除失敗をエラーとして集約し、残りの PVC の削除は継続する", func() {
		initial := []kubernetesEngineCephRBDVolumeRef{
			{PVName: "pv-1", ClaimNamespace: "default", ClaimName: "claim-1"},
			{PVName: "pv-2", ClaimNamespace: "default", ClaimName: "claim-2"},
		}
		listCalls := 0
		listKubernetesEngineCephRBDVolumesFn = func(_ api.KubernetesEngine) ([]kubernetesEngineCephRBDVolumeRef, error) {
			listCalls++
			if listCalls == 1 {
				return initial, nil
			}
			// pv-1 の PVC は削除に成功し Ceph-CSI が消し終えたが、pv-2 は削除要求自体が失敗しているため残る
			return []kubernetesEngineCephRBDVolumeRef{initial[1]}, nil
		}
		var deletedClaims []string
		deleteKubernetesEnginePersistentVolumeClaimFn = func(_ api.KubernetesEngine, namespace, name string) error {
			key := namespace + "/" + name
			if key == "default/claim-2" {
				return errors.New("delete pvc failed")
			}
			deletedClaims = append(deletedClaims, key)
			return nil
		}

		err := removeKubernetesEngineCephRBDImages(api.KubernetesEngine{})
		Expect(err).To(HaveOccurred(), "失敗した PVC について集約されたエラーを返す")
		Expect(err.Error()).To(ContainSubstring("claim-2"))
		Expect(deletedClaims).To(Equal([]string{"default/claim-1"}))
	})

	// PVC をマウント中の Pod が見つかった場合、PVC 削除の前にその Pod が強制削除されることを確認する
	// （pvc-protection finalizer で PVC 削除がブロックされるのを避けるため）。
	It("PVC をマウント中の Pod を、PVC の削除より先に強制削除する", func() {
		listVolumesOnceThenEmpty(kubernetesEngineCephRBDVolumeRef{PVName: "pv-1", ClaimNamespace: "default", ClaimName: "claim-1"})
		listKubernetesEnginePodsUsingPVCFn = func(_ api.KubernetesEngine, namespace, claimName string) ([]kubernetesEngineMountingPod, error) {
			Expect(namespace).To(Equal("default"))
			Expect(claimName).To(Equal("claim-1"))
			return []kubernetesEngineMountingPod{{Namespace: "default", Name: "app-pod"}}, nil
		}
		var order []string
		forceDeleteKubernetesEnginePodFn = func(_ api.KubernetesEngine, namespace, name string) error {
			order = append(order, "pod:"+namespace+"/"+name)
			return nil
		}
		deleteKubernetesEnginePersistentVolumeClaimFn = func(_ api.KubernetesEngine, namespace, name string) error {
			order = append(order, "pvc:"+namespace+"/"+name)
			return nil
		}

		Expect(removeKubernetesEngineCephRBDImages(api.KubernetesEngine{})).To(Succeed())
		Expect(order).To(Equal([]string{"pod:default/app-pod", "pvc:default/claim-1"}), "Pod の強制削除は PVC の削除より先")
	})

	// Pod の所有コントローラー（ReplicaSet 経由で Deployment に解決される）は、Pod の強制削除より先に削除され、
	// 同一コントローラーへの削除は1回だけ行われることを確認する（kube-system 以外が対象）。
	It("Pod の所有コントローラーを Pod の強制削除より先に、1回だけ削除する", func() {
		listVolumesOnceThenEmpty(kubernetesEngineCephRBDVolumeRef{PVName: "pv-1", ClaimNamespace: "default", ClaimName: "claim-1"})
		owner := &kubernetesEnginePodOwnerRef{Kind: "ReplicaSet", Name: "app-rs-abc"}
		listKubernetesEnginePodsUsingPVCFn = func(_ api.KubernetesEngine, namespace, claimName string) ([]kubernetesEngineMountingPod, error) {
			return []kubernetesEngineMountingPod{
				{Namespace: "default", Name: "app-pod-1", Owner: owner},
				{Namespace: "default", Name: "app-pod-2", Owner: owner},
			}, nil
		}
		resolveCalls := 0
		resolveKubernetesEngineTopLevelControllerFn = func(_ api.KubernetesEngine, namespace string, o kubernetesEnginePodOwnerRef) (kubernetesEnginePodOwnerRef, error) {
			resolveCalls++
			Expect(namespace).To(Equal("default"))
			Expect(o.Kind).To(Equal("ReplicaSet"))
			Expect(o.Name).To(Equal("app-rs-abc"))
			return kubernetesEnginePodOwnerRef{Kind: "Deployment", Name: "app"}, nil
		}
		var order []string
		deleteKubernetesEngineControllerFn = func(_ api.KubernetesEngine, namespace string, o kubernetesEnginePodOwnerRef) error {
			order = append(order, "controller:"+namespace+"/"+o.Kind+"/"+o.Name)
			return nil
		}
		forceDeleteKubernetesEnginePodFn = func(_ api.KubernetesEngine, namespace, name string) error {
			order = append(order, "pod:"+namespace+"/"+name)
			return nil
		}
		deleteKubernetesEnginePersistentVolumeClaimFn = func(_ api.KubernetesEngine, namespace, name string) error {
			order = append(order, "pvc:"+namespace+"/"+name)
			return nil
		}

		Expect(removeKubernetesEngineCephRBDImages(api.KubernetesEngine{})).To(Succeed())
		Expect(order).To(Equal([]string{
			"controller:default/Deployment/app",
			"pod:default/app-pod-1",
			"pod:default/app-pod-2",
			"pvc:default/claim-1",
		}))
		Expect(resolveCalls).To(Equal(2), "所有コントローラーの解決は Pod ごとに1回")
	})

	// PVC が kube-system ネームスペースにある場合は、参照 Pod の一覧取得・強制削除を行わず PVC 削除のみ行う。
	It("kube-system の PVC は、Pod の一覧取得も強制削除もせず、PVC の削除だけを行う", func() {
		listVolumesOnceThenEmpty(kubernetesEngineCephRBDVolumeRef{PVName: "pv-1", ClaimNamespace: "kube-system", ClaimName: "claim-1"})
		listKubernetesEnginePodsUsingPVCFn = func(_ api.KubernetesEngine, namespace, claimName string) ([]kubernetesEngineMountingPod, error) {
			Fail("kube-system の PVC では Pod の検索をしてはならない")
			return nil, nil
		}
		forceDeleteKubernetesEnginePodFn = func(_ api.KubernetesEngine, namespace, name string) error {
			Fail("kube-system の PVC では Pod の強制削除をしてはならない")
			return nil
		}
		var deletedClaims []string
		deleteKubernetesEnginePersistentVolumeClaimFn = func(_ api.KubernetesEngine, namespace, name string) error {
			deletedClaims = append(deletedClaims, namespace+"/"+name)
			return nil
		}

		Expect(removeKubernetesEngineCephRBDImages(api.KubernetesEngine{})).To(Succeed())
		Expect(deletedClaims).To(Equal([]string{"kube-system/claim-1"}))
	})

	// PVC が削除された後、ポーリングで PV の消失を確認できれば、その PV についてはエラーを返さない。
	It("PV が消えるまでポーリングし、消えたことを確認できたらエラーを返さない", func() {
		var slept []time.Duration
		kubernetesEngineCephRBDDeleteWaitSleepFn = func(d time.Duration) { slept = append(slept, d) }

		ref := kubernetesEngineCephRBDVolumeRef{PVName: "pv-1", ClaimNamespace: "default", ClaimName: "claim-1"}
		listCalls := 0
		listKubernetesEngineCephRBDVolumesFn = func(_ api.KubernetesEngine) ([]kubernetesEngineCephRBDVolumeRef, error) {
			listCalls++
			if listCalls == 1 {
				return []kubernetesEngineCephRBDVolumeRef{ref}, nil
			}
			// 2回目のポーリングで PV が消えている（Ceph-CSI が削除を完了した）ことを模擬する
			if listCalls >= 3 {
				return nil, nil
			}
			return []kubernetesEngineCephRBDVolumeRef{ref}, nil
		}
		deleteKubernetesEnginePersistentVolumeClaimFn = func(_ api.KubernetesEngine, _, _ string) error {
			return nil
		}

		Expect(removeKubernetesEngineCephRBDImages(api.KubernetesEngine{})).To(Succeed())
		Expect(slept).To(HaveLen(2), "PV が消えた時点でポーリングを止める")
	})

	// PV 一覧が空の場合は、Pod の強制削除も PVC の削除もポーリングも行わない。
	It("PV が1つもなければ、何も削除しない", func() {
		listKubernetesEngineCephRBDVolumesFn = func(_ api.KubernetesEngine) ([]kubernetesEngineCephRBDVolumeRef, error) {
			return nil, nil
		}
		listKubernetesEnginePodsUsingPVCFn = func(_ api.KubernetesEngine, _, _ string) ([]kubernetesEngineMountingPod, error) {
			Fail("PV がないときは Pod の検索をしてはならない")
			return nil, nil
		}
		deleteKubernetesEnginePersistentVolumeClaimFn = func(_ api.KubernetesEngine, _, _ string) error {
			Fail("PV がないときは PVC を削除してはならない")
			return nil
		}

		Expect(removeKubernetesEngineCephRBDImages(api.KubernetesEngine{})).To(Succeed())
	})
})

var _ = Describe("parseKubernetesEngineCephRBDVolumes", func() {
	// RBD 以外（CephFS 等）の PV は除外され、claimRef が欠けている PV も無視されることを確認する。
	It("RBD の PV だけを抽出し、CephFS や claimRef のない PV は除外する", func() {
		data := []byte(`{
		"items": [
			{"metadata":{"name":"pv-rbd"},"spec":{"csi":{"driver":"rbd.csi.ceph.com","volumeAttributes":{"pool":"rbdpool","imageName":"csi-vol-1"}},"claimRef":{"namespace":"default","name":"claim-1"}}},
			{"metadata":{"name":"pv-cephfs"},"spec":{"csi":{"driver":"cephfs.csi.ceph.com","volumeAttributes":{"fsName":"cephfs","subvolumeName":"csi-vol-2"}},"claimRef":{"namespace":"default","name":"claim-2"}}},
			{"metadata":{"name":"pv-no-claim"},"spec":{"csi":{"driver":"rbd.csi.ceph.com","volumeAttributes":{"pool":"rbdpool"}}}},
			{"metadata":{"name":"pv-no-csi"},"spec":{}}
		]
	}`)

		refs, err := parseKubernetesEngineCephRBDVolumes(data)
		Expect(err).NotTo(HaveOccurred())
		Expect(refs).To(HaveLen(1))
		Expect(refs[0].PVName).To(Equal("pv-rbd"))
		Expect(refs[0].ClaimNamespace).To(Equal("default"))
		Expect(refs[0].ClaimName).To(Equal("claim-1"))
	})
})
