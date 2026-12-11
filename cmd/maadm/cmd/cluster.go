package cmd

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/takara9/marmot/pkg/clusteradm"
)

var (
	clusterEtcdIP            string
	clusterUnderlayInterface string
	clusterDryRun            bool
	clusterForce             bool
	clusterMasterNode        string
)

var clusterCmd = &cobra.Command{
	Use:   "cluster",
	Short: "marmot クラスタの構成を管理します",
	Long:  `marmotd を介さず etcd や marmotd.json を直接変更して、ノードをクラスタへ編入、離脱させます。root 権限が必要です。`,
}

var clusterInitCmd = &cobra.Command{
	Use:   "init",
	Short: "シングルノードの marmot をクラスタのコントロールノードへ変更します",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := clusteradm.InitOptions{
			EtcdIP:            clusterEtcdIP,
			UnderlayInterface: clusterUnderlayInterface,
			DryRun:            clusterDryRun,
		}
		if !clusterForce {
			opts.Confirm = confirmPrompt
		}
		return clusteradm.Init(context.Background(), clusteradm.DefaultEnv(), opts, os.Stdout)
	},
}

var clusterJoinCmd = &cobra.Command{
	Use:   "join CLUSTER-UUID",
	Short: "このノードを、マスターノードのクラスタへ編入します",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := clusteradm.JoinOptions{
			ClusterID:         args[0],
			MasterNode:        clusterMasterNode,
			UnderlayInterface: clusterUnderlayInterface,
			DryRun:            clusterDryRun,
		}
		if !clusterForce {
			opts.Confirm = confirmPrompt
		}
		return clusteradm.Join(context.Background(), clusteradm.DefaultEnv(), opts, os.Stdout)
	},
}

var clusterLeaveCmd = &cobra.Command{
	Use:   "leave CLUSTER-UUID",
	Short: "このノードを、クラスタから離脱させます（このノード上の VM は削除されます）",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := clusteradm.LeaveOptions{ClusterID: args[0], DryRun: clusterDryRun}
		if !clusterForce {
			opts.Confirm = confirmPrompt
		}
		return clusteradm.Leave(context.Background(), clusteradm.DefaultEnv(), opts, os.Stdout)
	},
}

var clusterPruneNodeCmd = &cobra.Command{
	Use:   "prune-node CLUSTER-UUID NODE-NAME",
	Short: "応答しないノードが、クラスタに残した仮想ネットワークとホスト情報を取り除きます（VM は削除しません）",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := clusteradm.PruneOptions{ClusterID: args[0], NodeName: args[1], DryRun: clusterDryRun}
		if !clusterForce {
			opts.Confirm = confirmPrompt
		}
		return clusteradm.Prune(context.Background(), clusteradm.DefaultEnv(), opts, os.Stdout)
	},
}

var clusterPruneNetworksCmd = &cobra.Command{
	Use:   "prune-networks CLUSTER-UUID",
	Short: "存在しないノードの仮想ネットワークを検出して取り除きます（VM は削除しません）",
	Long:  `クラスタのホスト情報に存在しないノードの仮想ネットワークを検出して、そのノードの情報を取り除きます。ホスト情報が残っているノードは対象にしません。特定のノードを指定する場合は、prune-node を使います。`,
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := clusteradm.PruneNetworksOptions{ClusterID: args[0], DryRun: clusterDryRun}
		if !clusterForce {
			opts.Confirm = confirmPrompt
		}
		return clusteradm.PruneNetworks(context.Background(), clusteradm.DefaultEnv(), opts, os.Stdout)
	},
}

func confirmPrompt(string) bool {
	fmt.Print("続行しますか? [y/N]: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

var (
	clusterConfigFile     string
	clusterConfigClearTLS bool
)

var clusterConfigCmd = &cobra.Command{
	Use:   "config",
	Short: "クラスタで共有する設定（etcd）を、設定ファイルと同期します",
	Long: `クラスタの全ノードで共有する設定（共有設定と、ノードごとの上書き node_overrides、TLS の証明書と鍵）を、
設定ファイル（既定: ` + clusteradm.DefaultClusterConfigPath + `）と etcd の間で同期します。root 権限が必要です。
変更元は設定ファイルで、etcd は実行時の正です。marmotd は、起動時に etcd の共有設定を読みます。`,
}

var clusterConfigPushCmd = &cobra.Command{
	Use:   "push",
	Short: "設定ファイルを検証して、etcd へ反映します",
	Long: `設定ファイルを検証して、etcd の共有設定と node_overrides を、ファイルの内容に一致させます。
ファイルに無いノードの node_overrides は、etcd から削除します。
tls_cert_file と tls_key_file は、このノードで読む元のファイルのパスです。中身を etcd へ保存します。
両方を省略すると、etcd の TLS は変更しません。TLS を削除する（HTTP へ切り替える）ときは、--clear-tls を指定します。`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := clusteradm.ClusterConfigPushOptions{File: clusterConfigFile, DryRun: clusterDryRun, ClearTLS: clusterConfigClearTLS}
		if !clusterForce {
			opts.Confirm = confirmPrompt
		}
		return clusteradm.ClusterConfigPush(context.Background(), clusteradm.DefaultEnv(), opts, os.Stdout)
	},
}

var clusterConfigDiffCmd = &cobra.Command{
	Use:   "diff",
	Short: "設定ファイルと etcd の差分を表示します",
	Long:  `設定ファイルと etcd の差分を表示します。何も変更しません。TLS は、パスではなく、ファイルの指す中身の SHA-256 で比較します。`,
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return clusteradm.ClusterConfigDiff(context.Background(), clusteradm.DefaultEnv(), clusteradm.ClusterConfigDiffOptions{File: clusterConfigFile}, os.Stdout)
	},
}

var clusterConfigPullCmd = &cobra.Command{
	Use:   "pull",
	Short: "etcd の共有設定を、設定ファイルへ書き出します",
	Long: `etcd の共有設定と、すべてのノードの node_overrides を、設定ファイルへ書き出します。
設定ファイルを失ったときや、別のノードで編集するときに使います。
TLS の証明書と秘密鍵は書き出しません（tls_cert_file と tls_key_file も書き出しません）。`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return clusteradm.ClusterConfigPull(context.Background(), clusteradm.DefaultEnv(), clusteradm.ClusterConfigPullOptions{File: clusterConfigFile, Force: clusterForce}, os.Stdout)
	},
}

func init() {
	clusterConfigCmd.PersistentFlags().StringVarP(&clusterConfigFile, "file", "f", "", "設定ファイルのパス（既定: "+clusteradm.DefaultClusterConfigPath+"）")

	clusterConfigPushCmd.Flags().BoolVar(&clusterDryRun, "dry-run", false, "etcd との差分を表示するだけで、何も変更しない")
	clusterConfigPushCmd.Flags().BoolVar(&clusterForce, "force", false, "確認プロンプトを省略する")
	clusterConfigPushCmd.Flags().BoolVar(&clusterConfigClearTLS, "clear-tls", false, "etcd の TLS を削除する（HTTP へ切り替える）。ファイルの tls_cert_file と tls_key_file が空のときだけ指定できる")
	clusterConfigPullCmd.Flags().BoolVar(&clusterForce, "force", false, "設定ファイルが既にある場合に、上書きする")

	clusterConfigCmd.AddCommand(clusterConfigPushCmd)
	clusterConfigCmd.AddCommand(clusterConfigDiffCmd)
	clusterConfigCmd.AddCommand(clusterConfigPullCmd)
	clusterCmd.AddCommand(clusterConfigCmd)
}

func init() {
	clusterInitCmd.Flags().StringVar(&clusterEtcdIP, "etcd-ip", "", "etcd が待ち受け、他ノードへ公開する IPv4 アドレス（既定: --underlay-interface の IPv4 アドレス）")
	clusterInitCmd.Flags().StringVar(&clusterUnderlayInterface, "underlay-interface", "", "ノード間のオーバーレイに使うインターフェース（既定: 現在の default_underlay_interface、未設定なら br0）")
	clusterInitCmd.Flags().BoolVar(&clusterDryRun, "dry-run", false, "変更内容を表示するだけで、何も変更しない")
	clusterInitCmd.Flags().BoolVar(&clusterForce, "force", false, "確認プロンプトを省略する")

	clusterJoinCmd.Flags().StringVar(&clusterMasterNode, "master-node", "", "マスターノードの IP アドレス（必須。etcd のポートは 2379）")
	_ = clusterJoinCmd.MarkFlagRequired("master-node")
	clusterJoinCmd.Flags().StringVar(&clusterUnderlayInterface, "underlay-interface", "", "ノード間のオーバーレイに使うインターフェース（既定: br0）")
	clusterJoinCmd.Flags().BoolVar(&clusterDryRun, "dry-run", false, "変更内容を表示するだけで、何も変更しない")
	clusterJoinCmd.Flags().BoolVar(&clusterForce, "force", false, "確認プロンプトを省略する")

	clusterLeaveCmd.Flags().BoolVar(&clusterDryRun, "dry-run", false, "削除される VM とその他の変更内容を表示するだけで、何も変更しない")
	clusterLeaveCmd.Flags().BoolVar(&clusterForce, "force", false, "確認プロンプトを省略する")

	clusterPruneNodeCmd.Flags().BoolVar(&clusterDryRun, "dry-run", false, "削除される内容を表示するだけで、何も変更しない")
	clusterPruneNodeCmd.Flags().BoolVar(&clusterForce, "force", false, "確認プロンプトを省略する")

	clusterCmd.AddCommand(clusterInitCmd)
	clusterPruneNetworksCmd.Flags().BoolVar(&clusterDryRun, "dry-run", false, "削除される内容を表示するだけで、何も変更しない")
	clusterPruneNetworksCmd.Flags().BoolVar(&clusterForce, "force", false, "確認プロンプトを省略する")

	clusterCmd.AddCommand(clusterPruneNodeCmd)
	clusterCmd.AddCommand(clusterPruneNetworksCmd)
	clusterCmd.AddCommand(clusterLeaveCmd)
	clusterCmd.AddCommand(clusterJoinCmd)
	rootCmd.AddCommand(clusterCmd)
}
