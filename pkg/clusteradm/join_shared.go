package clusteradm

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
)

// hostBridgeSharedKeys は、host-bridge の IP ネットワークを決める共有項目。
// node_overrides で上書きできない（ノードごとに異なる範囲で更新すると、etcd 上の同じオブジェクトが競合する）ため、
// join するノードの marmotd.json に、共有値と異なる値があっても、維持できない。
var hostBridgeSharedKeys = []string{
	"host-bridge-ip-net-addr",
	"host-bridge-ip-addr-start",
	"host-bridge-ip-addr-end",
	"host-bridge-default",
}

const overlayMTUKey = "overlay_mtu"

// ClusterSharedConfig は、join が、マスターの etcd から読んだ共有設定と、このノードの node_overrides。
type ClusterSharedConfig struct {
	// 共有設定（node_overrides の適用前）。キャッシュと、差異の比較に使う
	Shared json.RawMessage
	// このノードの node_overrides。無ければ nil
	Overrides json.RawMessage
	// Shared に、このノードの node_overrides を適用した、実効値の共有項目（キーごとの生の値）
	Effective map[string]json.RawMessage
}

// ReadClusterSharedConfig は、マスターの etcd から、共有設定と、このノードの node_overrides を読む。
//
// 共有設定が登録されていないとき（共有設定の導入前に作られたクラスタ）は、nil を返す。
// このとき、join は、従来どおり、ローカルの marmotd.json を、そのまま使う。
// 読んだ内容は、marmotd が使う検証（ApplyClusterConfig）を通す。不正な共有設定を持つクラスタへ参加して、
// 起動に失敗することを、join の時点で検出するためである。
func ReadClusterSharedConfig(store ClusterStore, nodeName string) (*ClusterSharedConfig, error) {
	record, _, err := store.GetClusterConfig()
	if errors.Is(err, db.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("マスターの共有設定を取得できません: %w", err)
	}

	overrides, err := nodeOverrides(store, nodeName)
	if err != nil {
		return nil, err
	}

	// 先に、marmotd が起動時に使う検証を通す。不正な共有設定を持つクラスタへ参加して、
	// 起動に失敗することを、join の時点で検出するため
	if err := validateEffective(record.Config, overrides); err != nil {
		return nil, fmt.Errorf("マスターの共有設定が不正です（このノードで marmotd を起動できません）: %w", err)
	}
	shared, err := decodeObject(record.Config)
	if err != nil {
		return nil, fmt.Errorf("マスターの共有設定が不正です: %w", err)
	}
	effective, err := effectiveSharedKeys(shared, overrides)
	if err != nil {
		return nil, err
	}
	return &ClusterSharedConfig{Shared: record.Config, Overrides: overrides, Effective: effective}, nil
}

func nodeOverrides(store ClusterStore, nodeName string) (json.RawMessage, error) {
	all, err := store.ListNodeOverrides()
	if err != nil {
		return nil, fmt.Errorf("マスターの node_overrides を取得できません: %w", err)
	}
	return all[nodeName], nil
}

// effectiveSharedKeys は、共有設定に、このノードの node_overrides を重ねた、キーごとの値を返す。
func effectiveSharedKeys(shared map[string]json.RawMessage, overrides json.RawMessage) (map[string]json.RawMessage, error) {
	effective := make(map[string]json.RawMessage, len(shared))
	for key, raw := range shared {
		effective[key] = raw
	}
	if len(overrides) == 0 {
		return effective, nil
	}
	over, err := decodeObject(overrides)
	if err != nil {
		return nil, fmt.Errorf("このノードの node_overrides が不正です: %w", err)
	}
	for key, raw := range over {
		effective[key] = raw
	}
	return effective, nil
}

// validateEffective は、marmotd が起動時に行うのと同じ検証を、共有設定と node_overrides に行う。
// ceph_enabled は、このノードの /etc/ceph を検査するため、除いて検証する（push と同じ理由）。
// 値の形式は withoutCephEnabled が確認する。Ceph のファイルは、marmotd の起動時に検査される。
func validateEffective(shared, overrides json.RawMessage) error {
	sharedObject, err := decodeObject(shared)
	if err != nil {
		return err
	}
	sharedObject, err = withoutCephEnabled(sharedObject)
	if err != nil {
		return err
	}
	sharedJSON, err := json.Marshal(sharedObject)
	if err != nil {
		return err
	}

	var overridesJSON json.RawMessage
	if len(overrides) > 0 {
		overrideObject, err := decodeObject(overrides)
		if err != nil {
			return err
		}
		if overrideObject, err = withoutCephEnabled(overrideObject); err != nil {
			return err
		}
		if overridesJSON, err = json.Marshal(overrideObject); err != nil {
			return err
		}
	}
	_, err = marmotd.ApplyClusterConfig(&marmotd.MarmotdConfig{}, nil, sharedJSON, overridesJSON)
	return err
}

// HostBridgeDifference は、ローカルの marmotd.json と、クラスタの共有設定で、値が異なる host-bridge の項目。
type HostBridgeDifference struct {
	Key    string
	Local  string
	Shared string
}

func (d HostBridgeDifference) String() string {
	return fmt.Sprintf("%s: ローカル %s、クラスタ %s", d.Key, d.Local, d.Shared)
}

// HostBridgeDifferences は、ローカルの marmotd.json の host-bridge-* の値のうち、共有設定の値と異なるものを返す。
// 値が同じ（JSON として等しい）か、ローカルに無い項目は、含めない。共有設定に無く、ローカルにだけある項目は、
// 異なるものとして含める（join すると、ローカルの値が捨てられるため）。
func HostBridgeDifferences(localRaw []byte, cluster *ClusterSharedConfig) ([]HostBridgeDifference, error) {
	if cluster == nil {
		return nil, nil
	}
	_, local, err := parseJSONObject(localRaw)
	if err != nil {
		return nil, fmt.Errorf("marmotd.json を解析できません: %w", err)
	}

	var diffs []HostBridgeDifference
	for _, key := range hostBridgeSharedKeys {
		localValue, inLocal := local[key]
		if !inLocal {
			continue
		}
		shared, inShared := cluster.Effective[key]
		if inShared {
			equal, err := jsonEqual(localValue, shared)
			if err != nil {
				return nil, fmt.Errorf("%s を比較できません: %w", key, err)
			}
			if equal {
				continue
			}
		}
		sharedText := "（未設定）"
		if inShared {
			sharedText = compactJSON(shared)
		}
		diffs = append(diffs, HostBridgeDifference{Key: key, Local: compactJSON(localValue), Shared: sharedText})
	}
	return diffs, nil
}

func jsonEqual(a, b json.RawMessage) (bool, error) {
	var av, bv any
	if err := json.Unmarshal(a, &av); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &bv); err != nil {
		return false, err
	}
	return reflect.DeepEqual(av, bv), nil
}

func compactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return strings.TrimSpace(string(raw))
	}
	out, err := json.Marshal(v)
	if err != nil {
		return strings.TrimSpace(string(raw))
	}
	return string(out)
}

// MTUCheck は、このノードの underlay の MTU と、クラスタの overlay_mtu の比較結果。
type MTUCheck struct {
	// このノードの underlay の MTU から求めた、運べる overlay の MTU
	NodeOverlayMTU int
	// クラスタの overlay_mtu（共有設定。node_overrides の適用後）。設定されていなければ 0
	ClusterOverlayMTU int
}

// TooSmall は、このノードの underlay では、クラスタの overlay_mtu のパケットを、運べないかを返す。
// 運べないと、ゲストが、大きなパケットを送ると、このノードで、分割も配送もできず、通信が詰まる。
func (c MTUCheck) TooSmall() bool {
	return c.ClusterOverlayMTU > 0 && c.NodeOverlayMTU < c.ClusterOverlayMTU
}

func (c MTUCheck) String() string {
	return fmt.Sprintf("このノードの underlay が運べる overlay の MTU は %d ですが、クラスタの overlay_mtu は %d です", c.NodeOverlayMTU, c.ClusterOverlayMTU)
}

// CheckOverlayMTU は、このノードの underlay の MTU から求めた overlay の MTU と、クラスタの overlay_mtu を比較する。
// join は、overlay_mtu を計測して marmotd.json に書かない（共有項目で、共有値が使われるため）。
func CheckOverlayMTU(nodeOverlayMTU int, cluster *ClusterSharedConfig) (MTUCheck, error) {
	check := MTUCheck{NodeOverlayMTU: nodeOverlayMTU}
	if cluster == nil {
		return check, nil
	}
	raw, ok := cluster.Effective[overlayMTUKey]
	if !ok {
		return check, nil
	}
	value, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return check, fmt.Errorf("クラスタの %s が整数ではありません: %s", overlayMTUKey, raw)
	}
	check.ClusterOverlayMTU = value
	return check, nil
}

// NodeSideConfig は、join 後の marmotd.json の内容を作る。
// ノード固有の項目だけを残し、共有項目を取り除く。etcd_url と default_underlay_interface は、引数の値にする。
// 認識できないキーは、ノード側に残す（取りこぼさない）。Unclassified に、そのキーを返す。
func NodeSideConfig(localRaw []byte, etcdURL, underlayInterface string) (config []byte, removed, unclassified []string, err error) {
	split, err := SplitMarmotdConfig(localRaw)
	if err != nil {
		return nil, nil, nil, err
	}
	config, err = updateJSONStrings(split.Node, map[string]string{
		"etcd_url":                   etcdURL,
		"default_underlay_interface": underlayInterface,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return config, split.MovedKeys, split.Unclassified, nil
}

// ClusterConfigCacheFor は、join が書く、初回のキャッシュの内容を返す。
// marmotd は、共有設定を取得するたびに、更新する。etcd に届かない起動に備える。
// 共有設定が無ければ（nil）、書かない。
func ClusterConfigCacheFor(nodeName string, cluster *ClusterSharedConfig) *marmotd.ClusterConfigCache {
	if cluster == nil {
		return nil
	}
	return &marmotd.ClusterConfigCache{NodeName: nodeName, Shared: cluster.Shared, Overrides: cluster.Overrides}
}
