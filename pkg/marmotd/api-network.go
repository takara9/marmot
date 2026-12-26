package marmotd

import (
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/labstack/echo/v4"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

// クライアントから仮想ネットワークの情報を受け取って、仮想ネットワークを作成する
// ここでは、etcdに書き込むだけで、実際に仮想ネットワークを作成するのはコントローラー側で行う
func (s *Server) ApiCreateNetwork(ctx echo.Context) error {
	// クライアントから仮想ネットワークの情報を受け取る
	var spec api.VirtualNetwork

	if err := ctx.Bind(&spec); err != nil {
		slog.Error("failed to bind request body", "err", err)
		return echo.NewHTTPError(400, "invalid request body")
	}
	assignNodeNameIfUnset(&spec.Metadata, s.Ma.NodeName)
	if spec.Metadata.Labels == nil {
		labels := map[string]interface{}{}
		spec.Metadata.Labels = &labels
	}
	// コントローラー予約ラベルはクライアントが自由に設定できないよう、APIエントリポイントで削除する。
	// これを行わないと、悪意あるクライアントが kubernetesEngineId / managedBy を偽造し、
	// コントローラーに別クラスタの専用ネットワークとして認識させることができる。
	delete(*spec.Metadata.Labels, db.KubernetesEngineNetworkLabelOwner)
	delete(*spec.Metadata.Labels, db.KubernetesEngineNetworkLabelManagedBy)
	db.SetNetworkSyncLabels(*spec.Metadata.Labels, "head", "", s.Ma.NodeName)

	if err := applyVirtualNetworkDefaults(&spec, CurrentConfig(), s.Ma.Db); err != nil {
		slog.Error("failed to apply virtual network defaults", "err", err)
		return echo.NewHTTPError(400, err.Error())
	}

	// デバッグ
	jsonbytes, err := json.MarshalIndent(spec, "", "    ")
	if err != nil {
		slog.Error("failed to marshal request body", "err", err)
		return echo.NewHTTPError(500, "failed to marshal request body")
	}
	slog.Debug("request body", "body", string(jsonbytes))

	// 仮想ネットワークを作成する
	network, err := s.Ma.Db.CreateVirtualNetwork(spec)
	if err != nil {
		slog.Error("failed to create virtual network", "err", err)
		return echo.NewHTTPError(500, "failed to create virtual network")
	}

	return ctx.JSON(201, network)
}

// 参照のみ
// 仮想ネットワーク一覧を取得する
func (s *Server) ApiGetNetworks(ctx echo.Context) error {
	networks, err := s.Ma.Db.GetVirtualNetworks()
	if err != nil {
		slog.Error("failed to get virtual networks", "err", err)
		return echo.NewHTTPError(500, "failed to get virtual networks")
	}

	return ctx.JSON(http.StatusOK, networks)
}

// 参照のみ
// 指定IDの仮想ネットワークを取得する
func (s *Server) ApiGetNetworkById(ctx echo.Context, id string) error {
	network, err := s.Ma.Db.GetVirtualNetworkById(id)
	if err != nil {
		slog.Error("failed to get virtual network", "networkId", id, "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	return ctx.JSON(http.StatusOK, network)
}

// 仮想ネットワークをIDで削除する
// 実際に削除するのはコントローラー側で、ここではDBに削除タイムスタンプを設定するだけ
func (s *Server) ApiDeleteNetworkById(ctx echo.Context, id string) error {
	slog.Debug("===", "ApiDeleteNetworkById is called", "===")

	// UNKNOWN の判定と更新は、同じロックの中で行う。割当ノードが取り除かれている場合は、削除を拒否しない
	var rejected api.VirtualNetwork
	applied, err := s.Ma.Db.SetDeleteTimestampVirtualNetworkUnless(id, s.rejectUnknownNetwork(true, &rejected))
	if err != nil {
		slog.Error("ApiDeleteNetworkById() SetDeleteTimestampVirtualNetworkUnless failed", "networkId", id, "err", err)
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: networkUnknownMessage(rejected, "削除")})
	}

	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Accepted the request to delete the network")
	return ctx.JSON(http.StatusOK, resp)
}

// rejectUnknownNetwork は、UNKNOWN のネットワークへの操作を拒否する判定関数を返す。
// 拒否したネットワークは、メッセージの作成に使うため、rejected に保存する。
func (s *Server) rejectUnknownNetwork(allowWhenNodeRemoved bool, rejected *api.VirtualNetwork) func(api.VirtualNetwork) (bool, error) {
	return func(latest api.VirtualNetwork) (bool, error) {
		reject, err := shouldRejectUnknownNetworkOp(latest, allowWhenNodeRemoved, func(nodeName string) (bool, error) {
			if _, err := s.Ma.Db.GetHostStatus(nodeName); err != nil {
				if errors.Is(err, db.ErrNotFound) {
					return false, nil
				}
				return false, err
			}
			return true, nil
		})
		if reject {
			*rejected = latest
		}
		return reject, err
	}
}

// クライアントから仮想ネットワークの情報を受け取って、仮想ネットワークをIDで更新する
// ここでは、etcdに書き込むだけで、実際に仮想ネットワークを更新するのはコントローラー側で行う
func (s *Server) ApiUpdateNetworkById(ctx echo.Context, id string) error {
	var spec api.VirtualNetwork
	if err := ctx.Bind(&spec); err != nil {
		slog.Error("failed to bind request body", "err", err)
		return echo.NewHTTPError(400, "invalid request body")
	}

	var rejected api.VirtualNetwork
	applied, err := s.Ma.Db.UpdateVirtualNetworkUnless(id, spec, s.rejectUnknownNetwork(false, &rejected))
	if err != nil {
		slog.Error("failed to update virtual network", "err", err, "networkId", id)
		return echo.NewHTTPError(500, "failed to update virtual network")
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: networkUnknownMessage(rejected, "更新")})
	}

	var resp api.Success
	resp.Id = id
	resp.Message = util.StringPtr("Accepted the request to update the network")
	return ctx.JSON(http.StatusOK, resp)
}

// 参照のみ
// 全仮想ネットワーク配下のIPネットワークを一覧取得する
func (s *Server) ApiListIpNetworks(ctx echo.Context) error {
	vnets, err := s.Ma.Db.GetVirtualNetworks()
	if err != nil {
		slog.Error("failed to get virtual networks", "err", err)
		return echo.NewHTTPError(500, "failed to get virtual networks")
	}

	all := make([]api.IPNetwork, 0)
	for _, vnet := range vnets {
		ipnets, err := s.Ma.Db.GetIpNetworks(api.VirtualNetworkID(vnet))
		if err != nil {
			continue
		}
		all = append(all, ipnets...)
	}

	return ctx.JSON(http.StatusOK, all)
}

// 参照のみ
// 指定されたIPネットワークに割り当てられたIPアドレスのリストを取得する
func (s *Server) ApiGetIpAddressesByNetwork(ctx echo.Context, id string) error {
	slog.Debug("===", "ApiGetIpAddressesByNetwork is called", "===", "ipnetId", id)

	networks, err := s.Ma.Db.GetVirtualNetworks()
	if err != nil {
		slog.Error("failed to get virtual networks", "err", err)
		return echo.NewHTTPError(500, "failed to get virtual networks")
	}

	var vnetId string
	var found bool
	for _, vnet := range networks {
		ipnets, err := s.Ma.Db.GetIpNetworks(api.VirtualNetworkID(vnet))
		if err != nil {
			continue
		}
		for _, ipnet := range ipnets {
			if ipnet.Id == id {
				vnetId = api.VirtualNetworkID(vnet)
				found = true
				break
			}
		}
		if found {
			break
		}
	}

	if !found {
		slog.Warn("ip network not found", "ipnetId", id)
		return echo.NewHTTPError(404, "ip network not found")
	}

	addresses, err := s.Ma.Db.GetAllocatedIPs(vnetId, id)
	if err != nil {
		slog.Error("failed to get allocated ips", "err", err, "vnetId", vnetId, "ipnetId", id)
		return echo.NewHTTPError(500, "failed to get allocated ips")
	}

	return ctx.JSON(200, addresses)
}

// 参照のみ
// 指定された仮想ネットワークに割り当てられたIPネットワークのリストを取得する
func (s *Server) ApiGetNetworkIpNetworks(ctx echo.Context, id string) error {
	slog.Debug("===", "ApiGetNetworkIpNetworks is called", "===", "vnetId", id)

	// 仮想ネットワークIDから対応するIPネットワークを取得
	ipnets, err := s.Ma.Db.GetIpNetworks(id)
	if err != nil {
		slog.Error("failed to get ip networks", "err", err, "vnetId", id)
		return echo.NewHTTPError(500, "failed to get ip networks")
	}

	return ctx.JSON(200, ipnets)
}
