// Package buildinfo はバイナリのビルド情報を保持し、表示用に整形する。
package buildinfo

import (
	"fmt"
	"runtime"
	"strings"

	"github.com/takara9/marmot/api"
)

// APIVersion は api/marmot-api-v1.yaml の info.version と一致させること。
const APIVersion = "0.1.0"

const unknown = "unknown"

// ビルド時に -ldflags "-X" で上書きする。指定がなければ unknown のまま。
var (
	Number = unknown
	Commit = unknown
	Date   = unknown
)

// Get は実行中のバイナリのビルド情報を返す。
func Get() api.BuildInfo {
	number, commit, date := Number, Commit, Date
	goVersion, goos, goarch := runtime.Version(), runtime.GOOS, runtime.GOARCH
	return api.BuildInfo{
		BuildNumber: &number,
		Commit:      &commit,
		BuildDate:   &date,
		GoVersion:   &goVersion,
		Os:          &goos,
		Arch:        &goarch,
	}
}

// Format は "build 12, commit abc1234, 2026-01-01T00:00:00Z, go1.27.4, linux/amd64" の形式で返す。
// 値のない項目は省略し、すべて空なら空文字列を返す。
func Format(b *api.BuildInfo) string {
	if b == nil {
		return ""
	}
	var parts []string
	if v := deref(b.BuildNumber); v != "" {
		parts = append(parts, "build "+v)
	}
	if v := deref(b.Commit); v != "" {
		parts = append(parts, "commit "+v)
	}
	if v := deref(b.BuildDate); v != "" {
		parts = append(parts, v)
	}
	if v := deref(b.GoVersion); v != "" {
		parts = append(parts, v)
	}
	if goos, goarch := deref(b.Os), deref(b.Arch); goos != "" && goarch != "" {
		parts = append(parts, goos+"/"+goarch)
	} else if goos != "" {
		parts = append(parts, goos)
	} else if goarch != "" {
		parts = append(parts, goarch)
	}
	return strings.Join(parts, ", ")
}

// FormatVersion は "0.40.0 (build ...)" の形式で返す。ビルド情報がなければバージョンのみ返す。
func FormatVersion(version string, b *api.BuildInfo) string {
	if info := Format(b); info != "" {
		return fmt.Sprintf("%s (%s)", version, info)
	}
	return version
}

// VersionLines は version コマンドの text 出力行を返す。
// サーバー側の項目は、取得できたものだけを出力する。
func VersionLines(v api.Version) []string {
	var lines []string
	if v.ServerVersion != nil {
		lines = append(lines, "Server version  = "+FormatVersion(strings.TrimSpace(*v.ServerVersion), v.ServerBuild))
		for _, item := range []struct {
			label string
			value *string
		}{
			{"API version", v.ApiVersion},
			{"etcd version", v.EtcdVersion},
			{"libvirt version", v.LibvirtVersion},
			{"OVS version", v.OvsVersion},
			{"OVN version", v.OvnVersion},
		} {
			if val := deref(item.value); val != "" {
				lines = append(lines, fmt.Sprintf("%-15s = %s", item.label, val))
			}
		}
	}
	lines = append(lines, "Client version  = "+FormatVersion(strings.TrimSpace(v.ClientVersion), v.ClientBuild))
	return lines
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}
