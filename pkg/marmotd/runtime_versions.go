package marmotd

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"time"
)

const runtimeVersionTimeout = 3 * time.Second

// runtimeVersions は marmotd が依存する実行環境のバージョン。取得できない項目は空文字列。
type runtimeVersions struct {
	Etcd    string
	Libvirt string
	OVS     string
	OVN     string
}

// collectRuntimeVersions は各コンポーネントのバージョンを取得する。
// 失敗した項目は空のままにして、他の項目の取得は続ける。
func collectRuntimeVersions(ma *Marmot) runtimeVersions {
	var v runtimeVersions
	if ma == nil {
		return v
	}

	if ma.Db != nil && ma.Db.Cli != nil {
		if endpoints := ma.Db.Cli.Endpoints(); len(endpoints) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), runtimeVersionTimeout)
			resp, err := ma.Db.Cli.Status(ctx, endpoints[0])
			cancel()
			if err != nil {
				slog.Warn("failed to get etcd version", "err", err)
			} else {
				v.Etcd = resp.Version
			}
		}
	}

	if ma.Virt != nil && ma.Virt.Com != nil {
		if ver, err := ma.Virt.Com.GetLibVersion(); err != nil {
			slog.Warn("failed to get libvirt version", "err", err)
		} else {
			v.Libvirt = formatLibvirtVersion(ver)
		}
	}

	v.OVS = commandVersion("ovs-vsctl")
	v.OVN = commandVersion("ovn-nbctl")

	return v
}

// commandVersion は `<command> --version` を実行してバージョンを返す。取得できなければ空文字列。
func commandVersion(command string) string {
	ctx, cancel := context.WithTimeout(context.Background(), runtimeVersionTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, command, "--version").Output()
	if err != nil {
		slog.Warn("failed to get version", "command", command, "err", err)
		return ""
	}
	return parseCommandVersion(string(out))
}

// nonEmptyPtr は空文字列のとき nil を返し、API 応答から項目を省略する。
func nonEmptyPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// formatLibvirtVersion は libvirt の数値表現 (major*1000000 + minor*1000 + release) を "major.minor.release" にする。
func formatLibvirtVersion(v uint32) string {
	return fmt.Sprintf("%d.%d.%d", v/1000000, (v/1000)%1000, v%1000)
}

// parseCommandVersion は `ovs-vsctl --version` の先頭行 "ovs-vsctl (Open vSwitch) 3.3.0" や
// `ovn-nbctl --version` の先頭行 "ovn-nbctl 24.03.2" から末尾のバージョンを取り出す。
func parseCommandVersion(output string) string {
	firstLine, _, _ := strings.Cut(strings.TrimSpace(output), "\n")
	fields := strings.Fields(firstLine)
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}
