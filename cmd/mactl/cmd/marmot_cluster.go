package cmd

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/takara9/marmot/api"
	"go.yaml.in/yaml/v3"
)

var marmotClusterCmd = &cobra.Command{
	Use:   "cluster",
	Short: "Show marmot cluster members",
	Long:  `Show all marmot cluster member statuses, including node name, host id, and VM allocation counts.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runList(func() error {
			m, err := getClientConfig()
			if err != nil {
				fmt.Fprintln(os.Stderr, "Failed to get API client config:", err)
				os.Exit(1)
			}

			infoBody, _, err := m.GetMarmotClusterInfo()
			if err != nil {
				return fmt.Errorf("クラスタが有効ではありません: %w", err)
			}
			var info api.ClusterInfo
			if err := json.Unmarshal(infoBody, &info); err != nil {
				fmt.Fprintln(os.Stderr, "Failed to Unmarshal", err)
				return err
			}

			byteBody, _, err := m.GetMarmotCluster()
			if err != nil {
				fmt.Fprintln(os.Stderr, "エラー応答が返されました。", err)
				return nil
			}

			var statuses []api.HostStatus
			switch outputStyle {
			case "text":
				if err := json.Unmarshal(byteBody, &statuses); err != nil {
					fmt.Fprintln(os.Stderr, "Failed to Unmarshal", err)
					return err
				}
				fmt.Printf("ID: %s\n", info.ClusterId)
				printHostCluster(statuses)
				return nil

			case "json":
				if err := json.Unmarshal(byteBody, &statuses); err != nil {
					fmt.Fprintln(os.Stderr, "Failed to Unmarshal", err)
					return err
				}
				textJSON, err := json.MarshalIndent(statuses, "", "  ")
				if err != nil {
					fmt.Fprintln(os.Stderr, "Failed to Marshal", err)
					return err
				}
				fmt.Println(string(textJSON))
				return nil

			case "yaml":
				var data interface{}
				if err := json.Unmarshal(byteBody, &data); err != nil {
					fmt.Fprintln(os.Stderr, "Failed to Unmarshal", err)
					return err
				}
				textYAML, err := yaml.Marshal(data)
				if err != nil {
					fmt.Fprintln(os.Stderr, "Failed to Marshal", err)
					return err
				}
				fmt.Println(string(textYAML))
				return nil

			default:
				fmt.Println("output style must set text/json/yaml")
				return fmt.Errorf("output style must set text/json/yaml")
			}
		})
	},
}

func printHostCluster(statuses []api.HostStatus) {
	if len(statuses) == 0 {
		fmt.Println("No cluster members found.")
		return
	}

	sort.Slice(statuses, func(i, j int) bool {
		return stringVal(statuses[i].NodeName) < stringVal(statuses[j].NodeName)
	})

	fmt.Printf("%-16s %-10s %-10s %-15s %-6s %-7s %-10s %7s %10s %6s %7s %7s %8s %8s %8s %-7s %s\n",
		"NODE", "VERSION", "HOSTID", "IP", "LEADER", "STATE", "CORDON", "CAP_CPU", "CAP_MEM(MB)", "TOTAL", "RUNNING", "STOPPED", "VCPU", "MEM(MB)", "VNETS", "JUDGED", "AGE")
	now := time.Now()
	for _, s := range statuses {
		a := s.Allocation
		c := s.Capacity
		leader := ""
		if s.SchedulerLeader != nil && *s.SchedulerLeader {
			leader = "*"
		}
		fmt.Printf("%-16s %-10s %-10s %-15s %-6s %-7s %-10s %7d %10d %6d %7d %7d %8d %8d %8d %-7s %s\n",
			stringVal(s.NodeName),
			stringVal(s.MarmotVersion),
			stringVal(s.HostId),
			stringVal(s.IpAddress),
			leader,
			hostStateText(s, now),
			hostCordonText(s),
			capacityIntVal(c, func(x *api.HostCapacity) *int { return x.CpuCores }),
			capacityIntVal(c, func(x *api.HostCapacity) *int { return x.MemoryMB }),
			intVal(a, func(x *api.HostAllocation) *int { return x.TotalVMs }),
			intVal(a, func(x *api.HostAllocation) *int { return x.RunningVMs }),
			intVal(a, func(x *api.HostAllocation) *int { return x.StoppedVMs }),
			intVal(a, func(x *api.HostAllocation) *int { return x.AllocatedCpuCores }),
			intVal(a, func(x *api.HostAllocation) *int { return x.AllocatedMemoryMB }),
			intVal(a, func(x *api.HostAllocation) *int { return x.VirtualNetworks }),
			hostJudgedText(s),
			timeSinceText(s.CreationTimeStamp),
		)
	}
}

// hostHealthStaleAfter は、最終判定時刻がこの時間より古い場合に、判定結果を信用しない目安。
// クラスタコントローラーの判定ループは5秒間隔で、判定結果の更新は最大10秒間隔、リーダーの交代に約15秒かかる。
const hostHealthStaleAfter = 30 * time.Second

// hostStateText は、判定結果を、サーバーの状態（RUNNING など）と同じ大文字で返す（ACTIVE、SUSPECT、DOWN）。
// 未判定の場合、または、最終判定時刻が古い場合（クラスタコントローラーが動いていない可能性がある）は、N/A を返す。
func hostStateText(s api.HostStatus, now time.Time) string {
	if s.HealthState == nil || s.HealthJudgedAt == nil {
		return "N/A"
	}
	if now.Sub(*s.HealthJudgedAt) > hostHealthStaleAfter {
		return "N/A"
	}
	return strings.ToUpper(string(*s.HealthState))
}

// hostCordonText は、配置対象から外れていなければ -、外れていれば設定者を返す。設定者が不明な場合は N/A を返す。
func hostCordonText(s api.HostStatus) string {
	if s.Unschedulable == nil || !*s.Unschedulable {
		return "-"
	}
	if s.UnschedulableBy == nil {
		return "N/A"
	}
	return string(*s.UnschedulableBy)
}

// hostJudgedText は、最終判定時刻からの経過時間を返す。未判定の場合は N/A を返す。
func hostJudgedText(s api.HostStatus) string {
	if s.HealthJudgedAt == nil {
		return "N/A"
	}
	return timeSinceText(s.HealthJudgedAt)
}

func stringVal(v *string) string {
	if v == nil || *v == "" {
		return "N/A"
	}
	return *v
}

func intVal(a *api.HostAllocation, f func(*api.HostAllocation) *int) int {
	if a == nil {
		return 0
	}
	v := f(a)
	if v == nil {
		return 0
	}
	return *v
}

func capacityIntVal(c *api.HostCapacity, f func(*api.HostCapacity) *int) int {
	if c == nil {
		return 0
	}
	v := f(c)
	if v == nil {
		return 0
	}
	return *v
}

func init() {
	rootCmd.AddCommand(marmotClusterCmd)
}
