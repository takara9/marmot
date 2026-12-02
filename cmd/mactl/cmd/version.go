package cmd

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/buildinfo"
	"go.yaml.in/yaml/v3"
)

//go:embed version.txt
var version string

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "バージョンの表示",
	Long:  `marmot クライアントのバージョンを表示します。`,
	RunE: func(cmd *cobra.Command, args []string) error {
		m, err := getClientConfig()
		if err != nil {
			fmt.Fprintln(os.Stderr, "Failed to get API client config:", err)
			os.Exit(1)
		}

		cv := strings.TrimSpace(version)
		clientBuild := buildinfo.Get()
		ver := api.Version{ClientVersion: cv, ClientBuild: &clientBuild}

		JsonVersion, err := m.GetVersion()
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to get server version: %v\n", err)
		} else if JsonVersion != nil && JsonVersion.ServerVersion != nil {
			sv := strings.TrimSpace(*JsonVersion.ServerVersion)
			ver.ServerVersion = &sv
			ver.ServerBuild = JsonVersion.ServerBuild
			ver.ApiVersion = JsonVersion.ApiVersion
			ver.EtcdVersion = JsonVersion.EtcdVersion
			ver.LibvirtVersion = JsonVersion.LibvirtVersion
			ver.OvsVersion = JsonVersion.OvsVersion
			ver.OvnVersion = JsonVersion.OvnVersion
		}

		switch outputStyle {
		case "text":
			if ver.ServerVersion != nil {
				fmt.Println("Getting server Information...")
			}
			for _, line := range buildinfo.VersionLines(ver) {
				fmt.Println(line)
			}
			return nil
		case "json":
			textJson, err := json.MarshalIndent(ver, "", "    ")
			if err != nil {
				slog.Error("failed to marshal to JSON", "err", err)
				return err
			}
			fmt.Println(string(textJson))
			return nil
		case "yaml":
			textYaml, err := yaml.Marshal(ver)
			if err != nil {
				slog.Error("failed to marshal to YAML", "err", err)
				return err
			}
			fmt.Println(string(textYaml))
			return nil
		default:
			fmt.Println("output style must set text/json/yaml")
			return fmt.Errorf("output style must set text/json/yaml")
		}
	},
}

func init() {
	rootCmd.AddCommand(versionCmd)
}
