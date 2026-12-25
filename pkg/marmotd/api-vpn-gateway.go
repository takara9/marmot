package marmotd

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/labstack/echo/v4"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/util"
)

func (s *Server) ApiCreateVpnGateway(ctx echo.Context) error {
	var rec api.VpnGateway
	if err := ctx.Bind(&rec); err != nil {
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: "invalid request body"})
	}
	assignNodeNameIfUnset(&rec.Metadata, s.Ma.NodeName)
	if err := normalizeVpnGatewayResource(&rec); err != nil {
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: err.Error()})
	}
	created, err := s.Ma.Db.CreateVpnGateway(rec)
	if err != nil {
		if errors.Is(err, db.ErrFound) {
			return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: err.Error()})
		}
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: err.Error()})
	}
	return ctx.JSON(http.StatusCreated, created)
}

func (s *Server) ApiGetVpnGateways(ctx echo.Context) error {
	items, err := s.Ma.Db.GetVpnGateways()
	if err != nil {
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	return ctx.JSON(http.StatusOK, items)
}

func (s *Server) ApiGetVpnGatewayById(ctx echo.Context, id string) error {
	item, err := s.Ma.Db.GetVpnGatewayById(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	return ctx.JSON(http.StatusOK, item)
}

func (s *Server) ApiUpdateVpnGatewayById(ctx echo.Context, id string) error {
	current, err := s.Ma.Db.GetVpnGatewayById(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	var req api.VpnGateway
	if err := ctx.Bind(&req); err != nil {
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: "invalid request body"})
	}
	if err := normalizeVpnGatewaySpec(&req.Spec); err != nil {
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: err.Error()})
	}
	if changedImmutableVpnGatewayField(current, req) {
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: "immutable fields changed: spec.bindPublicIpAddress, spec.internalVirtualNetwork"})
	}
	current.Spec.RemoteCIDRs = req.Spec.RemoteCIDRs
	// 取得時点の状態で、最新の状態を上書きしないよう、状態は更新に含めない
	patch := current
	patch.Status = nil
	// UNKNOWN の判定と更新は、同じロックの中で行う
	var rejected api.VpnGateway
	applied, err := s.Ma.Db.UpdateVpnGatewayUnless(id, patch, s.rejectUnknownVpnGateway(false, &rejected))
	if err != nil {
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: vpnGatewayUnknownMessage(rejected, "更新")})
	}
	return ctx.JSON(http.StatusOK, api.Success{Id: id, Message: util.StringPtr("Accepted the request to update the vpn gateway")})
}

func (s *Server) ApiDeleteVpnGatewayById(ctx echo.Context, id string) error {
	// UNKNOWN の判定と更新は、同じロックの中で行う。所有ノードが取り除かれている場合は、削除を拒否しない
	var rejected api.VpnGateway
	applied, err := s.Ma.Db.SetDeleteTimestampVpnGatewayUnless(id, s.rejectUnknownVpnGateway(true, &rejected))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}
	if !applied {
		return ctx.JSON(http.StatusConflict, api.Error{Code: 1, Message: vpnGatewayUnknownMessage(rejected, "削除")})
	}
	return ctx.JSON(http.StatusOK, api.Success{Id: id, Message: util.StringPtr("Accepted the request to delete the vpn gateway")})
}

// shouldRejectUnknownVpnGatewayOp は、UNKNOWN の VPN ゲートウェイへの操作（更新、削除）を拒否するかを返す。
func shouldRejectUnknownVpnGatewayOp(vpnGateway api.VpnGateway, allowWhenNodeRemoved bool, hostExists func(nodeName string) (bool, error)) (bool, error) {
	isUnknown := vpnGateway.Status != nil && vpnGateway.Status.StatusCode == db.VPN_GATEWAY_UNKNOWN
	return shouldRejectUnknownOwnedOp(isUnknown, vpnGateway.Metadata.NodeName, allowWhenNodeRemoved, hostExists)
}

func vpnGatewayUnknownMessage(vpnGateway api.VpnGateway, operation string) string {
	return unknownOwnedMessage("VPN ゲートウェイ", vpnGateway.Metadata.Name, vpnGateway.Metadata.NodeName, operation)
}

// rejectUnknownVpnGateway は、UNKNOWN の VPN ゲートウェイへの操作を拒否する判定関数を返す。
// 拒否した VPN ゲートウェイは、メッセージの作成に使うため、rejected に保存する。
func (s *Server) rejectUnknownVpnGateway(allowWhenNodeRemoved bool, rejected *api.VpnGateway) func(api.VpnGateway) (bool, error) {
	return func(latest api.VpnGateway) (bool, error) {
		reject, err := shouldRejectUnknownVpnGatewayOp(latest, allowWhenNodeRemoved, s.hostExistsInCluster)
		if reject {
			*rejected = latest
		}
		return reject, err
	}
}

func (s *Server) ApiGetVpnGatewayCertById(ctx echo.Context, id string) error {
	item, err := s.Ma.Db.GetVpnGatewayById(id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "IDが存在しません"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	networkName := strings.TrimSpace(item.Spec.InternalVirtualNetwork)
	if networkName == "" {
		return ctx.JSON(http.StatusBadRequest, api.Error{Code: 1, Message: "spec.internalVirtualNetwork is empty"})
	}

	certPath := filepath.Join("/var/lib/marmot/vpn", filepath.Base(networkName)+".ovpn")
	content, err := os.ReadFile(certPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ctx.JSON(http.StatusNotFound, api.Error{Code: 1, Message: "vpn cert is not found"})
		}
		return ctx.JSON(http.StatusInternalServerError, api.Error{Code: 1, Message: err.Error()})
	}

	return ctx.Blob(http.StatusOK, "text/plain; charset=utf-8", content)
}

func changedImmutableVpnGatewayField(current api.VpnGateway, req api.VpnGateway) bool {
	return strings.TrimSpace(current.Spec.BindPublicIpAddress) != strings.TrimSpace(req.Spec.BindPublicIpAddress) ||
		strings.TrimSpace(current.Spec.InternalVirtualNetwork) != strings.TrimSpace(req.Spec.InternalVirtualNetwork)
}

func normalizeVpnGatewayResource(rec *api.VpnGateway) error {
	if rec == nil {
		return fmt.Errorf("vpn gateway is nil")
	}
	if strings.TrimSpace(rec.ApiVersion) == "" {
		return fmt.Errorf("apiVersion is required")
	}
	if strings.TrimSpace(rec.Kind) == "" {
		return fmt.Errorf("kind is required")
	}
	if strings.TrimSpace(rec.Metadata.Name) == "" {
		return fmt.Errorf("metadata.name is required")
	}
	return normalizeVpnGatewaySpec(&rec.Spec)
}

func normalizeVpnGatewaySpec(spec *api.VpnGatewaySpec) error {
	if spec == nil {
		return fmt.Errorf("spec is required")
	}
	publicIP := strings.TrimSpace(spec.BindPublicIpAddress)
	if publicIP == "" {
		return fmt.Errorf("spec.bindPublicIpAddress is required")
	}
	if ip := net.ParseIP(publicIP); ip == nil {
		return fmt.Errorf("spec.bindPublicIpAddress must be a valid IP address")
	}
	spec.BindPublicIpAddress = publicIP

	vnet := strings.TrimSpace(spec.InternalVirtualNetwork)
	if vnet == "" {
		return fmt.Errorf("spec.internalVirtualNetwork is required")
	}
	spec.InternalVirtualNetwork = vnet

	seen := map[string]struct{}{}
	normalized := make([]string, 0)
	if spec.RemoteCIDRs != nil {
		normalized = make([]string, 0, len(*spec.RemoteCIDRs))
		for _, cidr := range *spec.RemoteCIDRs {
			trimmed := strings.TrimSpace(cidr)
			if trimmed == "" {
				continue
			}
			ip, _, err := net.ParseCIDR(trimmed)
			if err != nil {
				return fmt.Errorf("spec.remoteCIDRs contains an invalid CIDR: %s", trimmed)
			}
			if ip == nil || ip.To4() == nil {
				return fmt.Errorf("spec.remoteCIDRs must contain only IPv4 CIDRs")
			}
			if _, ok := seen[trimmed]; ok {
				continue
			}
			seen[trimmed] = struct{}{}
			normalized = append(normalized, trimmed)
		}
	}
	sort.Strings(normalized)
	normalizedCIDRs := append([]string(nil), normalized...)
	spec.RemoteCIDRs = &normalizedCIDRs
	return nil
}
