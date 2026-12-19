package cmd

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/takara9/marmot/api"
	"github.com/takara9/marmot/pkg/db"
	"go.yaml.in/yaml/v3"
)

var getServerShowAll bool
var getResourceDownload bool
var getManifestFile string

// get all の実行中のみ true。空の種別を省略し、表示した種別の間に空行を挟む。
var getAllMode bool
var getAllPrinted bool

var getAllResourceNames = []string{
	"server",
	"network",
	"volume",
	"image",
	"gateway",
	"vpngateway",
	"applicationloadbalancer",
	"networkloadbalancer",
	"kubernetesengine",
}

var getCmd = &cobra.Command{
	Use:   "get [RESOURCE [NAME]]",
	Short: "Get resource(s) of a specific type",
	Long:  `Get resource(s) (server/srv, image/img, volume/vol, network/net, gateway/gw, vpngateway/vpngw, applicationloadbalancer/alb, networkloadbalancer/nlb, kubernetesengine/mke, storageclass/sc, cpumodel/cpu-model, all). If NAME is provided, show only that resource. Otherwise, list all resources. RESOURCE supports comma-separated values such as "srv,net". "all" lists every resource type (text output only) and can be narrowed with -l key=value. With -f, process manifest(s) and query by metadata.name for each document.`,
	Args:  cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(getManifestFile) != "" {
			if len(args) > 1 {
				return fmt.Errorf("with -f, get accepts at most one optional RESOURCE argument")
			}

			manifests, err := LoadManifests(getManifestFile)
			if err != nil {
				return fmt.Errorf("failed to load manifest: %w", err)
			}

			for index, manifest := range manifests {
				resourceName, err := ResolveResourceNameForManifest(manifest, args)
				if err != nil {
					return fmt.Errorf("manifest %d: %w", index+1, err)
				}

				name := strings.TrimSpace(ExtractMetadataName(manifest))
				if name == "" {
					return fmt.Errorf("manifest %d: metadata.name is required", index+1)
				}

				if err := getResourceByTypeAndName(resourceName, name); err != nil {
					return fmt.Errorf("manifest %d: %w", index+1, err)
				}
			}

			return nil
		}

		if len(args) < 1 {
			return fmt.Errorf("resource is required unless -f is specified")
		}

		resourceNames, err := parseGetResourceNames(args[0])
		if err != nil {
			return err
		}

		if len(resourceNames) == 1 && resourceNames[0] == "all" {
			return getAllResources(args[1:])
		}

		for _, resourceName := range resourceNames {
			if resourceName == "all" {
				return fmt.Errorf("\"all\" cannot be combined with other resources")
			}
		}

		// NAME 指定は単一リソース時のみ許可
		if len(resourceNames) > 1 && len(args) > 1 {
			return fmt.Errorf("NAME is not supported when multiple resources are specified")
		}

		// 単一リソースの場合のみ NAME を適用
		resourceSpec := ""
		if len(args) > 1 {
			resourceSpec = args[1]
		}

		for i, resourceName := range resourceNames {
			if i > 0 {
				fmt.Println()
			}
			if err := getResourceByTypeAndName(resourceName, resourceSpec); err != nil {
				return fmt.Errorf("resource %q: %w", resourceName, err)
			}
		}

		return nil
	},
}

func parseGetResourceNames(resourceArg string) ([]string, error) {
	parts := strings.Split(resourceArg, ",")
	resourceNames := make([]string, 0, len(parts))

	for _, part := range parts {
		name := normalizeResourceName(strings.TrimSpace(part))
		if name == "" {
			return nil, fmt.Errorf("resource is required unless -f is specified")
		}
		resourceNames = append(resourceNames, name)
	}

	return resourceNames, nil
}

func getAllResources(extraArgs []string) error {
	if len(extraArgs) > 0 {
		return fmt.Errorf("NAME is not supported with \"all\"")
	}
	if outputStyle != "text" {
		return fmt.Errorf("\"all\" supports text output only")
	}
	if watchMode {
		return fmt.Errorf("--watch is not supported with \"all\"")
	}
	if getResourceDownload {
		return fmt.Errorf("--download is not supported with \"all\"")
	}

	getAllMode = true
	getAllPrinted = false
	defer func() { getAllMode = false }()

	for _, resourceName := range getAllResourceNames {
		if err := getResourceByTypeAndName(resourceName, ""); err != nil {
			return fmt.Errorf("resource %q: %w", resourceName, err)
		}
	}

	if !getAllPrinted {
		fmt.Println("No resources found")
	}
	return nil
}

// skipEmptyAllSection は get all で件数 0 の種別を省略するか判定し、表示する種別の前に空行を出力する。
func skipEmptyAllSection(count int) bool {
	if !getAllMode {
		return false
	}
	if count == 0 {
		return true
	}
	if getAllPrinted {
		fmt.Println()
	}
	getAllPrinted = true
	return false
}

func getResourceByTypeAndName(resourceName string, resourceSpec string) error {
	// リソースタイプに応じて処理を分岐
	switch strings.ToLower(resourceName) {
	case "server", "node", "no":
		return getServerResources(resourceSpec)
	case "image":
		return getImageResources(resourceSpec)
	case "volume":
		return getVolumeResources(resourceSpec)
	case "network":
		return getNetworkResources(resourceSpec)
	case "gateway":
		return getGatewayResources(resourceSpec)
	case "vpngateway":
		return getVpnGatewayResources(resourceSpec)
	case "applicationloadbalancer":
		return getLoadBalancerResources(resourceSpec)
	case "networkloadbalancer":
		return getNetworkLoadBalancerResources(resourceSpec)
	case "kubernetesengine":
		return getKubernetesEngineResources(resourceSpec)
	case "cpumodel":
		return getCPUModelResources(resourceSpec)
	case "storageclass":
		return getStorageClassResources(resourceSpec)
	default:
		return fmt.Errorf("unknown resource type: %s", resourceName)
	}
}

func getLoadBalancerResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.GetLoadBalancers()
		if err != nil {
			return fmt.Errorf("failed to list application load balancers: %w", err)
		}

		var items []api.ApplicationLoadBalancer
		if err := json.Unmarshal(list, &items); err != nil {
			return fmt.Errorf("failed to parse application load balancers: %w", err)
		}

		if name != "" {
			filtered := make([]api.ApplicationLoadBalancer, 0)
			for _, item := range items {
				if item.Metadata.Name == name {
					filtered = append(filtered, item)
				}
			}
			items = filtered
			if len(items) == 0 {
				fmt.Printf("no application load balancer found with name %q\n", name)
				return nil
			}
		}

		if labelSelector != "" {
			items = filterByLabel(items, func(item api.ApplicationLoadBalancer) *map[string]interface{} { return item.Metadata.Labels })
		}
		if skipEmptyAllSection(len(items)) {
			return nil
		}

		sort.SliceStable(items, func(i, j int) bool {
			return creationTime(items[i].Status).Before(creationTime(items[j].Status))
		})

		switch outputStyle {
		case "text":
			fmt.Printf("%-16s  %-14s  %-16s  %-12s  %-9s  %-8s\n", "NAME", "INTERNAL-NET", "PUBLIC-IP", "STATUS", "LISTENERS", "AGE")
			fmt.Printf("%-16s  %-14s  %-16s  %-12s  %-9s  %-8s\n", "----", "------------", "---------", "------", "---------", "---")
			for _, item := range items {
				internalNet := "-"
				if strings.TrimSpace(item.Spec.InternalVirtualNetwork) != "" {
					internalNet = strings.TrimSpace(item.Spec.InternalVirtualNetwork)
				}
				publicIP := "-"
				if strings.TrimSpace(item.Spec.BindPublicIpAddress) != "" {
					publicIP = strings.TrimSpace(item.Spec.BindPublicIpAddress)
				}
				status := "-"
				if item.Status != nil && item.Status.Status != nil && strings.TrimSpace(*item.Status.Status) != "" {
					status = strings.TrimSpace(*item.Status.Status)
				}
				fmt.Printf("%-16s  %-14s  %-16s  %-12s  %-9d  %-8s\n", item.Metadata.Name, internalNet, publicIP, status, len(item.Spec.Listeners), formatServerAge(item.Status))
			}
			return nil
		case "json":
			data, _ := json.Marshal(items)
			fmt.Println(string(data))
			return nil
		case "yaml":
			data, err := yaml.Marshal(items)
			if err != nil {
				return fmt.Errorf("failed to marshal application load balancers to YAML: %w", err)
			}
			fmt.Print(string(data))
			return nil
		default:
			return fmt.Errorf("output style must be text/json/yaml")
		}
	}

	return runList(listFn)
}

func getNetworkLoadBalancerResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.GetNetworkLoadBalancers()
		if err != nil {
			return fmt.Errorf("failed to list network load balancers: %w", err)
		}

		var items []api.NetworkLoadBalancer
		if err := json.Unmarshal(list, &items); err != nil {
			return fmt.Errorf("failed to parse network load balancers: %w", err)
		}

		if name != "" {
			filtered := make([]api.NetworkLoadBalancer, 0)
			for _, item := range items {
				if item.Metadata.Name == name {
					filtered = append(filtered, item)
				}
			}
			items = filtered
			if len(items) == 0 {
				fmt.Printf("no network load balancer found with name %q\n", name)
				return nil
			}
		}

		if labelSelector != "" {
			items = filterByLabel(items, func(item api.NetworkLoadBalancer) *map[string]interface{} { return item.Metadata.Labels })
		}
		if skipEmptyAllSection(len(items)) {
			return nil
		}

		sort.SliceStable(items, func(i, j int) bool {
			return creationTime(items[i].Status).Before(creationTime(items[j].Status))
		})

		switch outputStyle {
		case "text":
			fmt.Printf("%-16s  %-14s  %-16s  %-12s  %-9s  %-8s\n", "NAME", "INTERNAL-NET", "PUBLIC-IP", "STATUS", "LISTENERS", "AGE")
			fmt.Printf("%-16s  %-14s  %-16s  %-12s  %-9s  %-8s\n", "----", "------------", "---------", "------", "---------", "---")
			for _, item := range items {
				internalNet := "-"
				if strings.TrimSpace(item.Spec.InternalVirtualNetwork) != "" {
					internalNet = strings.TrimSpace(item.Spec.InternalVirtualNetwork)
				}
				publicIP := "-"
				if strings.TrimSpace(item.Spec.BindPublicIpAddress) != "" {
					publicIP = strings.TrimSpace(item.Spec.BindPublicIpAddress)
				}
				status := "-"
				if item.Status != nil && item.Status.Status != nil && strings.TrimSpace(*item.Status.Status) != "" {
					status = strings.TrimSpace(*item.Status.Status)
				}
				fmt.Printf("%-16s  %-14s  %-16s  %-12s  %-9d  %-8s\n", item.Metadata.Name, internalNet, publicIP, status, len(item.Spec.Listeners), formatServerAge(item.Status))
			}
			return nil
		case "json":
			data, _ := json.Marshal(items)
			fmt.Println(string(data))
			return nil
		case "yaml":
			data, err := yaml.Marshal(items)
			if err != nil {
				return fmt.Errorf("failed to marshal network load balancers to YAML: %w", err)
			}
			fmt.Print(string(data))
			return nil
		default:
			return fmt.Errorf("output style must be text/json/yaml")
		}
	}

	return runList(listFn)
}

func getKubernetesEngineResources(name string) error {
	if getResourceDownload {
		return downloadKubernetesEngineKubeconfig(name)
	}

	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.GetKubernetesEngines()
		if err != nil {
			return fmt.Errorf("failed to list kubernetes engines: %w", err)
		}

		var items []api.KubernetesEngine
		if err := json.Unmarshal(list, &items); err != nil {
			return fmt.Errorf("failed to parse kubernetes engines: %w", err)
		}

		if name != "" {
			filtered := make([]api.KubernetesEngine, 0)
			for _, item := range items {
				if item.Metadata.Name == name {
					filtered = append(filtered, item)
				}
			}
			items = filtered
			if len(items) == 0 {
				fmt.Printf("no kubernetes engine found with name %q\n", name)
				return nil
			}
		}

		if labelSelector != "" {
			items = filterByLabel(items, func(item api.KubernetesEngine) *map[string]interface{} { return item.Metadata.Labels })
		}
		if skipEmptyAllSection(len(items)) {
			return nil
		}

		sort.SliceStable(items, func(i, j int) bool {
			return creationTime(items[i].Status).Before(creationTime(items[j].Status))
		})

		switch outputStyle {
		case "text":
			fmt.Printf("%-16s  %-8s  %-6s  %-12s  %-8s\n", "NAME", "VERSION", "NODES", "STATUS", "AGE")
			fmt.Printf("%-16s  %-8s  %-6s  %-12s  %-8s\n", "----", "-------", "-----", "------", "---")
			for _, item := range items {
				status := "-"
				if item.Status != nil && item.Status.Status != nil && strings.TrimSpace(*item.Status.Status) != "" {
					status = strings.TrimSpace(*item.Status.Status)
				}
				fmt.Printf("%-16s  %-8s  %-6d  %-12s  %-8s\n", item.Metadata.Name, item.Spec.Version, item.Spec.Nodes, status, formatServerAge(item.Status))
			}
			return nil
		case "json":
			data, _ := json.Marshal(items)
			fmt.Println(string(data))
			return nil
		case "yaml":
			data, err := yaml.Marshal(items)
			if err != nil {
				return fmt.Errorf("failed to marshal kubernetes engines to YAML: %w", err)
			}
			fmt.Print(string(data))
			return nil
		default:
			return fmt.Errorf("output style must be text/json/yaml")
		}
	}

	return runList(listFn)
}

func getServerResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.GetServers()
		if err != nil {
			return fmt.Errorf("failed to list servers: %w", err)
		}

		var servers []api.Server
		if err := json.Unmarshal(list, &servers); err != nil {
			return fmt.Errorf("failed to parse servers: %w", err)
		}

		servers = filterVisibleServers(servers, getServerShowAll)

		// NAME でフィルター
		if name != "" {
			servers = filterServersByName(servers, name)
			if len(servers) == 0 {
				fmt.Printf("no server found with name %q\n", name)
				return nil
			}
		}

		// ラベルでフィルター
		if labelSelector != "" {
			servers = filterServersByLabel(servers, labelSelector)
		}

		// 出力
		if skipEmptyAllSection(len(servers)) {
			return nil
		}
		return outputServers(servers)
	}

	return runList(listFn)
}

func filterVisibleServers(servers []api.Server, showAll bool) []api.Server {
	if showAll {
		return servers
	}

	result := make([]api.Server, 0, len(servers))
	for _, s := range servers {
		if hasManagedByLabel(s.Metadata.Labels) {
			continue
		}
		result = append(result, s)
	}

	return result
}

func hasManagedByLabel(labels *map[string]interface{}) bool {
	if labels == nil {
		return false
	}
	_, exists := (*labels)["managedBy"]
	return exists
}

func getImageResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.GetImages()
		if err != nil {
			return fmt.Errorf("failed to list images: %w", err)
		}

		var images []api.Image
		if err := json.Unmarshal(list, &images); err != nil {
			return fmt.Errorf("failed to parse images: %w", err)
		}

		// NAME でフィルター
		if name != "" {
			images = filterImagesByName(images, name)
			if len(images) == 0 {
				fmt.Printf("no image found with name %q\n", name)
				return nil
			}
		}

		// ラベルでフィルター
		if labelSelector != "" {
			images = filterImagesByLabel(images, labelSelector)
		}

		clusterNodeCount := 0
		clusterBody, _, clusterErr := m.GetMarmotCluster()
		if clusterErr == nil {
			var statuses []api.HostStatus
			if err := json.Unmarshal(clusterBody, &statuses); err == nil {
				clusterNodeCount = len(statuses)
			}
		}

		// 出力
		if skipEmptyAllSection(len(images)) {
			return nil
		}
		return outputImages(images, clusterNodeCount)
	}

	return runList(listFn)
}

func getVolumeResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.ListVolumes()
		if err != nil {
			return fmt.Errorf("failed to list volumes: %w", err)
		}

		var volumes []api.Volume
		if err := json.Unmarshal(list, &volumes); err != nil {
			return fmt.Errorf("failed to parse volumes: %w", err)
		}

		// volume 一覧は通常 data kind のみ。-a のときは全件表示。
		volumes = filterDataKindVolumes(volumes, getServerShowAll)

		// NAME でフィルター
		if name != "" {
			volumes = filterVolumesByName(volumes, name)
			if len(volumes) == 0 {
				fmt.Printf("no volume found with name %q\n", name)
				return nil
			}
		}

		// ラベルでフィルター
		if labelSelector != "" {
			volumes = filterVolumesByLabel(volumes, labelSelector)
		}

		// 出力
		if skipEmptyAllSection(len(volumes)) {
			return nil
		}
		return outputVolumes(volumes)
	}

	return runList(listFn)
}

func getNetworkResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.GetVirtualNetworks()
		if err != nil {
			return fmt.Errorf("failed to list networks: %w", err)
		}

		var networks []api.VirtualNetwork
		if err := json.Unmarshal(list, &networks); err != nil {
			return fmt.Errorf("failed to parse networks: %w", err)
		}

		// NAME でフィルター
		if name != "" {
			networks = filterNetworksByName(networks, name)
			if len(networks) == 0 {
				fmt.Printf("no network found with name %q\n", name)
				return nil
			}
		}

		// ラベルでフィルター
		if labelSelector != "" {
			networks = filterNetworksByLabel(networks, labelSelector)
		}

		// 出力
		if skipEmptyAllSection(len(networks)) {
			return nil
		}
		return outputNetworks(networks)
	}

	return runList(listFn)
}

func getGatewayResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.GetGateways()
		if err != nil {
			return fmt.Errorf("failed to list gateways: %w", err)
		}

		var gateways []api.Gateway
		if err := json.Unmarshal(list, &gateways); err != nil {
			return fmt.Errorf("failed to parse gateways: %w", err)
		}

		if name != "" {
			gateways = filterGatewaysByName(gateways, name)
			if len(gateways) == 0 {
				fmt.Printf("no gateway found with name %q\n", name)
				return nil
			}
		}

		if labelSelector != "" {
			gateways = filterGatewaysByLabel(gateways, labelSelector)
		}

		if skipEmptyAllSection(len(gateways)) {
			return nil
		}
		return outputGateways(gateways)
	}

	return runList(listFn)
}

func getVpnGatewayResources(name string) error {
	if getResourceDownload {
		return downloadVpnGatewayCert(name)
	}

	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.GetVpnGateways()
		if err != nil {
			return fmt.Errorf("failed to list vpn gateways: %w", err)
		}

		var items []api.VpnGateway
		if err := json.Unmarshal(list, &items); err != nil {
			return fmt.Errorf("failed to parse vpn gateways: %w", err)
		}

		if name != "" {
			filtered := make([]api.VpnGateway, 0)
			for _, item := range items {
				if item.Metadata.Name == name {
					filtered = append(filtered, item)
				}
			}
			items = filtered
			if len(items) == 0 {
				fmt.Printf("no vpn gateway found with name %q\n", name)
				return nil
			}
		}

		if labelSelector != "" {
			items = filterByLabel(items, func(item api.VpnGateway) *map[string]interface{} { return item.Metadata.Labels })
		}
		if skipEmptyAllSection(len(items)) {
			return nil
		}

		sort.SliceStable(items, func(i, j int) bool {
			return creationTime(items[i].Status).Before(creationTime(items[j].Status))
		})

		switch outputStyle {
		case "text":
			fmt.Printf("%-14s  %-14s  %-16s  %-12s  %-8s\n", "NAME", "INTERNAL-NET", "PUBLIC-IP", "STATUS", "AGE")
			fmt.Printf("%-14s  %-14s  %-16s  %-12s  %-8s\n", "----", "------------", "---------", "------", "---")
			for _, g := range items {
				internalNet := "-"
				if strings.TrimSpace(g.Spec.InternalVirtualNetwork) != "" {
					internalNet = strings.TrimSpace(g.Spec.InternalVirtualNetwork)
				}
				publicIP := "-"
				if strings.TrimSpace(g.Spec.BindPublicIpAddress) != "" {
					publicIP = strings.TrimSpace(g.Spec.BindPublicIpAddress)
				}
				status := "-"
				if g.Status != nil && g.Status.Status != nil && strings.TrimSpace(*g.Status.Status) != "" {
					status = strings.TrimSpace(*g.Status.Status)
				}
				fmt.Printf("%-14s  %-14s  %-16s  %-12s  %-8s\n", g.Metadata.Name, internalNet, publicIP, status, formatServerAge(g.Status))
			}
			return nil
		case "json":
			data, _ := json.Marshal(items)
			fmt.Println(string(data))
			return nil
		case "yaml":
			data, _ := json.Marshal(items)
			fmt.Println(string(data))
			return nil
		default:
			return fmt.Errorf("output style must be text/json/yaml")
		}
	}

	return runList(listFn)
}

func downloadVpnGatewayCert(name string) error {
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return fmt.Errorf("--download requires NAME: mactl get vpngateway <name> --download")
	}

	m, err := getClientConfig()
	if err != nil {
		return fmt.Errorf("failed to get client config: %w", err)
	}

	list, _, err := m.GetVpnGateways()
	if err != nil {
		return fmt.Errorf("failed to list vpn gateways: %w", err)
	}

	var items []api.VpnGateway
	if err := json.Unmarshal(list, &items); err != nil {
		return fmt.Errorf("failed to parse vpn gateways: %w", err)
	}

	matches := make([]api.VpnGateway, 0)
	for _, item := range items {
		if strings.TrimSpace(item.Metadata.Name) == trimmedName {
			matches = append(matches, item)
		}
	}

	if len(matches) == 0 {
		return fmt.Errorf("vpn gateway %q not found", trimmedName)
	}
	if len(matches) > 1 {
		return fmt.Errorf("multiple vpn gateways found with name %q; please query by id via API", trimmedName)
	}

	body, _, err := m.GetVpnGatewayCertById(api.VpnGatewayID(matches[0]))
	if err != nil {
		return fmt.Errorf("failed to download vpn profile: %w", err)
	}

	filename := trimmedName + ".ovpn"
	if err := os.WriteFile(filename, body, 0600); err != nil {
		return fmt.Errorf("failed to write %q: %w", filename, err)
	}

	absPath, err := filepath.Abs(filename)
	if err != nil {
		fmt.Printf("vpn profile downloaded: %s\n", filename)
		return nil
	}
	fmt.Printf("vpn profile downloaded: %s\n", absPath)
	return nil
}

func downloadKubernetesEngineKubeconfig(name string) error {
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" {
		return fmt.Errorf("--download requires NAME: mactl get kubernetesengine <name> --download")
	}

	m, err := getClientConfig()
	if err != nil {
		return fmt.Errorf("failed to get client config: %w", err)
	}

	list, _, err := m.GetKubernetesEngines()
	if err != nil {
		return fmt.Errorf("failed to list kubernetes engines: %w", err)
	}

	var items []api.KubernetesEngine
	if err := json.Unmarshal(list, &items); err != nil {
		return fmt.Errorf("failed to parse kubernetes engines: %w", err)
	}

	matches := make([]api.KubernetesEngine, 0)
	for _, item := range items {
		if strings.TrimSpace(item.Metadata.Name) == trimmedName {
			matches = append(matches, item)
		}
	}

	if len(matches) == 0 {
		return fmt.Errorf("kubernetes engine %q not found", trimmedName)
	}
	if len(matches) > 1 {
		return fmt.Errorf("multiple kubernetes engines found with name %q; please query by id via API", trimmedName)
	}

	body, _, err := m.GetKubernetesEngineKubeconfigById(api.KubernetesEngineID(matches[0]))
	if err != nil {
		return fmt.Errorf("failed to download kubeconfig: %w", err)
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to resolve home directory: %w", err)
	}

	kubeDir := filepath.Join(homeDir, ".kube")
	if err := os.MkdirAll(kubeDir, 0700); err != nil {
		return fmt.Errorf("failed to create %q: %w", kubeDir, err)
	}

	configPath := filepath.Join(kubeDir, "config")
	if err := os.WriteFile(configPath, body, 0600); err != nil {
		return fmt.Errorf("failed to write %q: %w", configPath, err)
	}

	fmt.Printf("kubeconfig downloaded: %s\n", configPath)
	return nil
}

// フィルター関数
func filterServersByName(servers []api.Server, name string) []api.Server {
	var result []api.Server
	for _, s := range servers {
		if s.Metadata.Name == name {
			result = append(result, s)
		}
	}
	return result
}

func filterServersByLabel(servers []api.Server, labelFilter string) []api.Server {
	var result []api.Server
	for _, s := range servers {
		if MatchesLabel(convertLabels(s.Metadata.Labels), labelFilter) {
			result = append(result, s)
		}
	}
	return result
}

func filterImagesByName(images []api.Image, name string) []api.Image {
	var result []api.Image
	for _, img := range images {
		if img.Metadata.Name == name {
			result = append(result, img)
		}
	}
	return result
}

func filterImagesByLabel(images []api.Image, labelFilter string) []api.Image {
	var result []api.Image
	for _, img := range images {
		if MatchesLabel(convertLabels(img.Metadata.Labels), labelFilter) {
			result = append(result, img)
		}
	}
	return result
}

func filterVolumesByName(volumes []api.Volume, name string) []api.Volume {
	var result []api.Volume
	for _, v := range volumes {
		if v.Metadata.Name == name {
			result = append(result, v)
		}
	}
	return result
}

func filterVolumesByLabel(volumes []api.Volume, labelFilter string) []api.Volume {
	var result []api.Volume
	for _, v := range volumes {
		if MatchesLabel(convertLabels(v.Metadata.Labels), labelFilter) {
			result = append(result, v)
		}
	}
	return result
}

func filterDataKindVolumes(volumes []api.Volume, showAll bool) []api.Volume {
	if showAll {
		return volumes
	}

	var result []api.Volume
	for _, v := range volumes {
		if v.Spec.Kind == nil {
			continue
		}
		if strings.TrimSpace(*v.Spec.Kind) == "data" {
			result = append(result, v)
		}
	}
	return result
}

func filterNetworksByName(networks []api.VirtualNetwork, name string) []api.VirtualNetwork {
	var result []api.VirtualNetwork
	for _, n := range networks {
		if n.Metadata.Name == name {
			result = append(result, n)
		}
	}
	return result
}

func filterNetworksByLabel(networks []api.VirtualNetwork, labelFilter string) []api.VirtualNetwork {
	var result []api.VirtualNetwork
	for _, n := range networks {
		if MatchesLabel(convertLabels(n.Metadata.Labels), labelFilter) {
			result = append(result, n)
		}
	}
	return result
}

func filterGatewaysByName(gateways []api.Gateway, name string) []api.Gateway {
	var result []api.Gateway
	for _, g := range gateways {
		if g.Metadata.Name == name {
			result = append(result, g)
		}
	}
	return result
}

func filterGatewaysByLabel(gateways []api.Gateway, labelFilter string) []api.Gateway {
	var result []api.Gateway
	for _, g := range gateways {
		if MatchesLabel(convertLabels(g.Metadata.Labels), labelFilter) {
			result = append(result, g)
		}
	}
	return result
}

// ヘルパー関数
func filterByLabel[T any](items []T, labels func(T) *map[string]interface{}) []T {
	result := make([]T, 0, len(items))
	for _, item := range items {
		if MatchesLabel(convertLabels(labels(item)), labelSelector) {
			result = append(result, item)
		}
	}
	return result
}

func convertLabels(labels *map[string]interface{}) map[string]interface{} {
	if labels == nil {
		return make(map[string]interface{})
	}
	return *labels
}

func formatMemoryGB(memoryMB *int) string {
	if memoryMB == nil {
		return "-"
	}
	gb := float64(*memoryMB) / 1024.0
	if gb == math.Trunc(gb) {
		return fmt.Sprintf("%.0f", gb)
	}
	return fmt.Sprintf("%.1f", gb)
}

func formatServerIPCIDR(s api.Server) string {
	if s.Spec.NetworkInterface == nil {
		return "-"
	}

	entries := make([]string, 0)
	for _, nic := range *s.Spec.NetworkInterface {
		if nic.Address == nil || strings.TrimSpace(*nic.Address) == "" {
			continue
		}

		address := strings.TrimSpace(*nic.Address)
		if nic.Netmasklen != nil {
			entries = append(entries, fmt.Sprintf("%s/%d", address, *nic.Netmasklen))
			continue
		}
		if nic.Netmask != nil && strings.TrimSpace(*nic.Netmask) != "" {
			entries = append(entries, fmt.Sprintf("%s/%s", address, strings.TrimSpace(*nic.Netmask)))
			continue
		}
		entries = append(entries, address)
	}

	if len(entries) == 0 {
		return "-"
	}
	return strings.Join(entries, ",")
}

func formatServerAge(status *api.Status) string {
	ct := creationTime(status)
	if ct.IsZero() {
		return "-"
	}

	elapsed := time.Since(ct)
	if elapsed < 0 {
		return "0s"
	}

	if elapsed < time.Minute {
		return fmt.Sprintf("%ds", int(elapsed.Seconds()))
	}
	if elapsed < time.Hour {
		return fmt.Sprintf("%dm", int(elapsed.Minutes()))
	}
	if elapsed < 24*time.Hour {
		return fmt.Sprintf("%dh", int(elapsed.Hours()))
	}
	if elapsed < 30*24*time.Hour {
		return fmt.Sprintf("%dd", int(elapsed.Hours()/24))
	}

	return ct.Local().Format("2006-01-02")
}

func truncatePath(path string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(path) <= max {
		return path
	}
	base := filepath.Base(path)
	baseWithPrefix := ".../" + base
	if len(baseWithPrefix) <= max {
		return baseWithPrefix
	}
	if max <= 3 {
		return path[:max]
	}
	return "..." + path[len(path)-(max-3):]
}

// 末尾を "..." に置き換えて max 文字に収める
func truncateRight(s string, max int) string {
	if len(s) <= max || max <= 3 {
		return s
	}
	return s[:max-3] + "..."
}

// 出力関数
func outputServers(servers []api.Server) error {
	switch outputStyle {
	case "text":
		sort.SliceStable(servers, func(i, j int) bool {
			return creationTime(servers[i].Status).Before(creationTime(servers[j].Status))
		})
		//fmt.Println("NAME            NODE       STATUS     CPU  RAM(MB)  IP-ADDRESS       NETWORK        AGE")
		//fmt.Println("----            ----       ------     ---  -------  ----------       -------        ---")
		fmt.Printf("%-15s  %-12s  %-12s  %-3s  %-7s  %-12s  %-15s  %-15s  %s\n",
			"NAME",
			"NODE",
			"STATUS",
			"CPU",
			"RAM(MB)",
			"IMAGE",
			"IP-ADDRESS",
			"NETWORK",
			"AGE",
		)
		fmt.Printf("%-15s  %-12s  %-12s  %-3s  %-7s  %-12s  %-15s  %-15s  %s\n",
			"----",
			"----",
			"------",
			"---",
			"-------",
			"-----",
			"----------",
			"-------",
			"---",
		)

		for _, s := range servers {
			node := "-"
			if s.Metadata.NodeName != nil && *s.Metadata.NodeName != "" {
				node = *s.Metadata.NodeName
			}
			cpu := "-"
			if s.Spec.Cpu != nil {
				cpu = fmt.Sprintf("%d", *s.Spec.Cpu)
			}
			ram := "-"
			if s.Spec.Memory != nil {
				ram = fmt.Sprintf("%d", *s.Spec.Memory)
			}
			image := "-"
			if s.Spec.MmImage != nil && *s.Spec.MmImage != "" {
				image = truncateRight(*s.Spec.MmImage, 12)
			}
			status := "-"
			if s.Status != nil && s.Status.Status != nil && *s.Status.Status != "" {
				status = *s.Status.Status
			}
			age := formatServerAge(s.Status)
			networkLines := serverNetworkLines(s)

			// --all なし時:
			// - mgmt 以外のネットワークがあれば mgmt を隠す(mgmtは常に強制接続されるノイズのため, issue #696)
			// - mgmt しかなければ表示を維持
			// - N/A/N/A はノイズなので隠す
			filteredLines := networkLines
			if !getServerShowAll {
				hasNonMgmtNetwork := false
				for _, line := range networkLines {
					if line.network != "mgmt" && line.network != "N/A" {
						hasNonMgmtNetwork = true
						break
					}
				}

				filteredLines = make([]serverNetworkLine, 0, len(networkLines))
				for _, line := range networkLines {
					if hasNonMgmtNetwork && line.network == "mgmt" {
						continue
					}
					if line.address == "N/A" && line.network == "N/A" {
						continue
					}
					filteredLines = append(filteredLines, line)
				}
				// Ensure we have at least one line to display
				if len(filteredLines) == 0 {
					filteredLines = []serverNetworkLine{{address: "N/A", network: "N/A"}}
				}
			}

			fmt.Printf("%-15s  %-12s  %-12s  %-3s  %-7s  %-12s  %-15s  %-15s  %s\n",
				s.Metadata.Name,
				node,
				status,
				cpu,
				ram,
				image,
				filteredLines[0].address,
				filteredLines[0].network,
				age,
			)
			for _, networkLine := range filteredLines[1:] {
				fmt.Printf("%-15s  %-12s  %-12s  %-3s  %-7s  %-12s  %-15s  %-15s  %s\n",
					"",
					"",
					"",
					"",
					"",
					"",
					networkLine.address,
					networkLine.network,
					"",
				)
			}
		}
		return nil

	case "json":
		data, _ := json.Marshal(servers)
		fmt.Println(string(data))
		return nil

	case "yaml":
		data, err := yaml.Marshal(servers)
		if err != nil {
			return fmt.Errorf("failed to marshal servers to YAML: %w", err)
		}
		fmt.Print(string(data))
		return nil

	default:
		return fmt.Errorf("output style must be text/json/yaml")
	}
}

func outputImages(images []api.Image, clusterNodeCount int) error {
	switch outputStyle {
	case "text":
		if getServerShowAll {
			sort.SliceStable(images, func(i, j int) bool {
				return creationTime(images[i].Status).Before(creationTime(images[j].Status))
			})
			fmt.Println("NAME            NODE-NAME  STATUS     ROLE     LV   QCOW2  AGE")
			fmt.Println("----            ---------  ------     ------   --   -----  ---")
			for _, img := range images {
				nodeName := "-"
				if img.Metadata.NodeName != nil && strings.TrimSpace(*img.Metadata.NodeName) != "" {
					nodeName = strings.TrimSpace(*img.Metadata.NodeName)
				}

				status := "-"
				if img.Status != nil && img.Status.Status != nil && strings.TrimSpace(*img.Status.Status) != "" {
					status = strings.TrimSpace(*img.Status.Status)
				}

				role := "master"
				if img.Metadata.Labels != nil {
					if db.GetFollowerSyncRole(*img.Metadata.Labels) == "follower" {
						role = "replica"
					}
				}

				hasLV := "no"
				if (img.Spec.LvPath != nil && strings.TrimSpace(*img.Spec.LvPath) != "") ||
					(img.Spec.LogicalVolume != nil && strings.TrimSpace(*img.Spec.LogicalVolume) != "") {
					hasLV = "yes"
				}

				hasQcow2 := normalizeImageQcow2(img)

				fmt.Printf("%-14s  %-9s  %-9s  %-7s  %-6s  %-5s  %s\n",
					img.Metadata.Name,
					nodeName,
					status,
					role,
					hasLV,
					hasQcow2,
					formatServerAge(img.Status),
				)
			}
			return nil
		}

		aggregated := summarizeImagesWithTotalNodes(images, clusterNodeCount)
		sort.SliceStable(aggregated, func(i, j int) bool {
			return creationTime(aggregated[i].ageStatus).Before(creationTime(aggregated[j].ageStatus))
		})
		fmt.Println("NAME            STATUS     SYNCED    LV     QCOW2  AGE")
		fmt.Println("----            ------     ------    ------  -----  ---")
		for _, row := range aggregated {
			fmt.Printf("%-14s  %-9s  %-8s  %-6s  %-5s  %s\n",
				row.name,
				row.status,
				row.synced,
				row.hasLV,
				row.hasQcow2,
				formatServerAge(row.ageStatus),
			)
		}
		return nil

	case "json":
		data, _ := json.Marshal(images)
		fmt.Println(string(data))
		return nil

	case "yaml":
		data, err := yaml.Marshal(images)
		if err != nil {
			return fmt.Errorf("failed to marshal images to YAML: %w", err)
		}
		fmt.Print(string(data))
		return nil

	default:
		return fmt.Errorf("output style must be text/json/yaml")
	}
}

type imageSummary struct {
	name      string
	status    string
	synced    string
	hasLV     string
	hasQcow2  string
	ageStatus *api.Status
}

func summarizeImages(images []api.Image) []imageSummary {
	return summarizeImagesWithTotalNodes(images, 0)
}

func summarizeImagesWithTotalNodes(images []api.Image, totalNodes int) []imageSummary {
	if totalNodes <= 0 {
		totalNodes = collectUniqueNodeCount(images)
	}
	byName := map[string][]api.Image{}
	for _, img := range images {
		name := strings.TrimSpace(img.Metadata.Name)
		if name == "" {
			continue
		}
		byName[name] = append(byName[name], img)
	}

	result := make([]imageSummary, 0, len(byName))
	for name, group := range byName {
		result = append(result, summarizeImageGroup(name, group, totalNodes))
	}

	return result
}

func summarizeImageGroup(name string, images []api.Image, totalNodes int) imageSummary {
	nodeSet := map[string]struct{}{}
	statusSet := map[string]struct{}{}
	lvSet := map[string]struct{}{}
	qcow2Set := map[string]struct{}{}

	var ageStatus *api.Status
	for _, img := range images {
		nodeName := ""
		if img.Metadata.NodeName != nil {
			nodeName = strings.TrimSpace(*img.Metadata.NodeName)
		}
		if nodeName != "" {
			nodeSet[nodeName] = struct{}{}
		}

		statusSet[normalizeImageStatus(img)] = struct{}{}
		lvSet[normalizeImageLV(img)] = struct{}{}
		qcow2Set[normalizeImageQcow2(img)] = struct{}{}

		if ageStatus == nil || creationTime(img.Status).Before(creationTime(ageStatus)) {
			ageStatus = img.Status
		}
	}

	status := firstMapKey(statusSet)
	if len(statusSet) > 1 {
		status = "MIXED"
	}

	lv := firstMapKey(lvSet)
	if len(lvSet) > 1 {
		lv = "mixed"
	}

	qcow2 := firstMapKey(qcow2Set)
	if len(qcow2Set) > 1 {
		qcow2 = "mixed"
	}

	expectedNodes := totalNodes
	if expectedNodes <= 0 {
		expectedNodes = len(nodeSet)
	}
	uniform := len(statusSet) == 1 && len(qcow2Set) == 1
	complete := uniform && len(nodeSet) == expectedNodes && status == "AVAILABLE"

	synced := "N/A"
	if expectedNodes > 1 && status != "FAILED" {
		synced = "DEGRADE"
		if complete {
			synced = "COMPLETE"
		}
	}

	return imageSummary{
		name:      name,
		status:    status,
		synced:    synced,
		hasLV:     lv,
		hasQcow2:  qcow2,
		ageStatus: ageStatus,
	}
}

func collectUniqueNodeCount(images []api.Image) int {
	nodes := map[string]struct{}{}
	for _, img := range images {
		if img.Metadata.NodeName == nil {
			continue
		}
		nodeName := strings.TrimSpace(*img.Metadata.NodeName)
		if nodeName == "" {
			continue
		}
		nodes[nodeName] = struct{}{}
	}
	return len(nodes)
}

func normalizeImageStatus(img api.Image) string {
	if img.Status == nil || img.Status.Status == nil || strings.TrimSpace(*img.Status.Status) == "" {
		return "-"
	}
	return strings.TrimSpace(*img.Status.Status)
}

func normalizeImageLV(img api.Image) string {
	if (img.Spec.LvPath != nil && strings.TrimSpace(*img.Spec.LvPath) != "") ||
		(img.Spec.LogicalVolume != nil && strings.TrimSpace(*img.Spec.LogicalVolume) != "") {
		return "yes"
	}
	return "no"
}

func normalizeImageQcow2(img api.Image) string {
	if normalizeImageStatus(img) == "WAITING" {
		return "no"
	}
	if img.Spec.Qcow2Path != nil && strings.TrimSpace(*img.Spec.Qcow2Path) != "" {
		return "yes"
	}
	return "no"
}

func firstMapKey(m map[string]struct{}) string {
	for k := range m {
		return k
	}
	return "-"
}

func getCPUModelResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		body, _, err := m.GetMarmotCluster()
		if err != nil {
			return fmt.Errorf("failed to get cluster host status: %w", err)
		}

		var hosts []api.HostStatus
		if err := json.Unmarshal(body, &hosts); err != nil {
			return fmt.Errorf("failed to parse cluster host status: %w", err)
		}

		// NAME でノード名を絞り込む
		if name != "" {
			filtered := make([]api.HostStatus, 0, 1)
			for _, h := range hosts {
				if h.NodeName != nil && *h.NodeName == name {
					filtered = append(filtered, h)
				}
			}
			if len(filtered) == 0 {
				fmt.Printf("no node found with name %q\n", name)
				return nil
			}
			hosts = filtered
		}

		return outputCPUModels(hosts)
	}

	return runList(listFn)
}

func outputCPUModels(hosts []api.HostStatus) error {
	switch outputStyle {
	case "text", "wide":
		if len(hosts) == 0 {
			fmt.Println("No resources found")
			return nil
		}

		type row struct{ model, node, maxMHz, minMHz, bogoMips string }
		rows := make([]row, 0, len(hosts))
		modelW := len("MODEL")
		for _, h := range hosts {
			r := row{model: "-", node: strOrDash(h.NodeName), maxMHz: "-", minMHz: "-", bogoMips: "-"}
			if h.Capacity != nil {
				r.model = strOrDash(h.Capacity.CpuModel)
				if h.Capacity.CpuMaxMHz != nil {
					r.maxMHz = fmt.Sprintf("%.1f", *h.Capacity.CpuMaxMHz)
				}
				if h.Capacity.CpuMinMHz != nil {
					r.minMHz = fmt.Sprintf("%.1f", *h.Capacity.CpuMinMHz)
				}
				if h.Capacity.BogoMips != nil {
					r.bogoMips = fmt.Sprintf("%.2f", *h.Capacity.BogoMips)
				}
			}
			if len(r.model) > modelW {
				modelW = len(r.model)
			}
			rows = append(rows, r)
		}
		sort.SliceStable(rows, func(i, j int) bool {
			if rows[i].model != rows[j].model {
				return rows[i].model < rows[j].model
			}
			return rows[i].node < rows[j].node
		})

		if outputStyle == "wide" {
			fmt.Printf("%-*s  %-12s  %-10s  %-10s  %s\n", modelW, "MODEL", "NODE", "MAX(MHz)", "MIN(MHz)", "BOGOMIPS")
			fmt.Printf("%-*s  %-12s  %-10s  %-10s  %s\n", modelW, "-----", "----", "--------", "--------", "--------")
			for _, r := range rows {
				fmt.Printf("%-*s  %-12s  %-10s  %-10s  %s\n", modelW, r.model, r.node, r.maxMHz, r.minMHz, r.bogoMips)
			}
			return nil
		}
		fmt.Printf("%-*s  %s\n", modelW, "MODEL", "NODE")
		fmt.Printf("%-*s  %s\n", modelW, "-----", "----")
		for _, r := range rows {
			fmt.Printf("%-*s  %s\n", modelW, r.model, r.node)
		}
		return nil

	case "json":
		data, _ := json.Marshal(hosts)
		fmt.Println(string(data))
		return nil

	case "yaml":
		data, err := yaml.Marshal(hosts)
		if err != nil {
			return fmt.Errorf("failed to marshal cpu models to YAML: %w", err)
		}
		fmt.Print(string(data))
		return nil

	default:
		return fmt.Errorf("output style must be text/wide/json/yaml")
	}
}

func getStorageClassResources(name string) error {
	listFn := func() error {
		m, err := getClientConfig()
		if err != nil {
			return fmt.Errorf("failed to get client config: %w", err)
		}

		list, _, err := m.ListStorageClasses()
		if err != nil {
			return fmt.Errorf("failed to list storage classes: %w", err)
		}

		var classes []api.StorageClass
		if err := json.Unmarshal(list, &classes); err != nil {
			return fmt.Errorf("failed to parse storage classes: %w", err)
		}

		if name != "" {
			filtered := make([]api.StorageClass, 0, 1)
			for _, c := range classes {
				if c.Name == name {
					filtered = append(filtered, c)
				}
			}
			if len(filtered) == 0 {
				fmt.Printf("no storage class found with name %q\n", name)
				return nil
			}
			classes = filtered
		}

		return outputStorageClasses(classes)
	}

	return runList(listFn)
}

func outputStorageClasses(classes []api.StorageClass) error {
	switch outputStyle {
	case "text":
		if len(classes) == 0 {
			fmt.Println("No resources found")
			return nil
		}
		fmt.Printf("%-20s  %-5s  %-20s  %s\n", "NAME", "TYPE", "VOLUME-GROUP", "POOL")
		fmt.Printf("%-20s  %-5s  %-20s  %s\n", "----", "----", "------------", "----")
		for _, c := range classes {
			fmt.Printf("%-20s  %-5s  %-20s  %s\n", c.Name, c.Type, strOrDash(c.VolumeGroup), strOrDash(c.Pool))
		}
		return nil

	case "json":
		data, _ := json.Marshal(classes)
		fmt.Println(string(data))
		return nil

	case "yaml":
		data, err := yaml.Marshal(classes)
		if err != nil {
			return fmt.Errorf("failed to marshal storage classes to YAML: %w", err)
		}
		fmt.Print(string(data))
		return nil

	default:
		return fmt.Errorf("output style must be text/json/yaml")
	}
}

func outputVolumes(volumes []api.Volume) error {
	switch outputStyle {
	case "text", "wide":
		wide := outputStyle == "wide"
		sort.SliceStable(volumes, func(i, j int) bool {
			return creationTime(volumes[i].Status).Before(creationTime(volumes[j].Status))
		})
		nameW, pathW := 16, 18
		ageW := 3
		if wide {
			nameW = 28
			for _, v := range volumes {
				if l := len(formatServerAge(v.Status)); l > ageW {
					ageW = l
				}
			}
		}
		if wide {
			fmt.Printf("%-*s  %-10s  %-4s  %-5s  %-13s  %-5s  %-8s  %-9s  %-*s  %s\n",
				nameW, "NAME", "NODE", "KIND", "TYPE", "STORAGE-CLASS", "iSCSI", "SIZE(GB)", "STATUS", ageW, "AGE", "PATH")
			fmt.Printf("%-*s  %-10s  %-4s  %-5s  %-13s  %-5s  %-8s  %-9s  %-*s  %s\n",
				nameW, "----", "----", "----", "----", "-------------", "-----", "--------", "------", ageW, "---", "----")
		} else {
			fmt.Printf("%-*s  %-10s  %-4s  %-5s  %-13s  %-5s  %-8s  %-9s  %-*s  %s\n",
				nameW, "NAME", "NODE", "KIND", "TYPE", "STORAGE-CLASS", "iSCSI", "SIZE(GB)", "STATUS", pathW, "PATH", "AGE")
			fmt.Printf("%-*s  %-10s  %-4s  %-5s  %-13s  %-5s  %-8s  %-9s  %-*s  %s\n",
				nameW, "----", "----", "----", "----", "-------------", "-----", "--------", "------", pathW, "----", "---")
		}
		for _, v := range volumes {
			name := truncateRight(v.Metadata.Name, nameW)
			size := 0
			if v.Spec.Size != nil {
				size = *v.Spec.Size
			}

			node := "-"
			if v.Metadata.NodeName != nil && strings.TrimSpace(*v.Metadata.NodeName) != "" {
				node = strings.TrimSpace(*v.Metadata.NodeName)
			}

			volKind := "-"
			if v.Spec.Kind != nil && strings.TrimSpace(*v.Spec.Kind) != "" {
				volKind = strings.TrimSpace(*v.Spec.Kind)
			}

			volType := ""
			if v.Spec.Type != nil {
				volType = *v.Spec.Type
			}

			storageClass := "-"
			if v.Spec.StorageClass != nil && strings.TrimSpace(*v.Spec.StorageClass) != "" {
				storageClass = strings.TrimSpace(*v.Spec.StorageClass)
			}

			iscsi := "-"
			if v.Spec.Iscsi != nil {
				iscsi = fmt.Sprintf("%t", *v.Spec.Iscsi)
			}

			status := "-"
			if v.Status != nil && v.Status.Status != nil && strings.TrimSpace(*v.Status.Status) != "" {
				status = strings.TrimSpace(*v.Status.Status)
			}

			path := "-"
			if v.Spec.Path != nil && strings.TrimSpace(*v.Spec.Path) != "" {
				path = strings.TrimSpace(*v.Spec.Path)
				if !wide {
					path = truncatePath(path, pathW)
				}
			}

			if wide {
				fmt.Printf("%-*s  %-10s  %-4s  %-5s  %-13s  %-5s  %-8d  %-9s  %-*s  %s\n",
					nameW,
					name,
					node,
					volKind,
					volType,
					storageClass,
					iscsi,
					size,
					status,
					ageW,
					formatServerAge(v.Status),
					path,
				)
				continue
			}

			fmt.Printf("%-*s  %-10s  %-4s  %-5s  %-13s  %-5s  %-8d  %-9s  %-*s  %s\n",
				nameW,
				name,
				node,
				volKind,
				volType,
				storageClass,
				iscsi,
				size,
				status,
				pathW,
				path,
				formatServerAge(v.Status),
			)
		}
		return nil

	case "json":
		data, _ := json.Marshal(volumes)
		fmt.Println(string(data))
		return nil

	case "yaml":
		data, err := yaml.Marshal(volumes)
		if err != nil {
			return fmt.Errorf("failed to marshal volumes to YAML: %w", err)
		}
		fmt.Print(string(data))
		return nil

	default:
		return fmt.Errorf("output style must be text/wide/json/yaml")
	}
}

func outputNetworks(networks []api.VirtualNetwork) error {
	switch outputStyle {
	case "text":
		sort.SliceStable(networks, func(i, j int) bool {
			return creationTime(networks[i].Status).Before(creationTime(networks[j].Status))
		})
		fmt.Printf("%-14s  %-9s  %-12s  %-12s  %-8s  %-14s\n",
			"NAME",
			"NODE",
			"BRIDGE",
			"STATUS",
			"AGE",
			"IP-NET",
		)
		fmt.Printf("%-14s  %-9s  %-12s  %-12s  %-8s  %-14s\n",
			"----",
			"---------",
			"-----------",
			"----------",
			"---",
			"--------------",
		)

		for _, n := range networks {
			nodeName := "-"
			if n.Metadata.NodeName != nil && strings.TrimSpace(*n.Metadata.NodeName) != "" {
				nodeName = strings.TrimSpace(*n.Metadata.NodeName)
			}

			bridgeName := "-"
			if n.Spec.BridgeName != nil && strings.TrimSpace(*n.Spec.BridgeName) != "" {
				bridgeName = strings.TrimSpace(*n.Spec.BridgeName)
			}

			ipNet := "-"
			if n.Spec.IPNetworkAddress != nil && strings.TrimSpace(*n.Spec.IPNetworkAddress) != "" {
				ipNet = strings.TrimSpace(*n.Spec.IPNetworkAddress)
			}

			status := "-"
			if n.Status != nil && n.Status.Status != nil && strings.TrimSpace(*n.Status.Status) != "" {
				status = strings.TrimSpace(*n.Status.Status)
			}

			fmt.Printf("%-14s  %-9s  %-12s  %-12s  %-8s  %-14s\n",
				n.Metadata.Name,
				nodeName,
				bridgeName,
				status,
				formatServerAge(n.Status),
				ipNet,
			)
		}
		return nil

	case "json":
		data, _ := json.Marshal(networks)
		fmt.Println(string(data))
		return nil

	case "yaml":
		data, err := yaml.Marshal(networks)
		if err != nil {
			return fmt.Errorf("failed to marshal networks to YAML: %w", err)
		}
		fmt.Print(string(data))
		return nil

	default:
		return fmt.Errorf("output style must be text/json/yaml")
	}
}

func outputGateways(gateways []api.Gateway) error {
	switch outputStyle {
	case "text":
		sort.SliceStable(gateways, func(i, j int) bool {
			return creationTime(gateways[i].Status).Before(creationTime(gateways[j].Status))
		})
		fmt.Printf("%-14s  %-14s  %-16s  %-12s  %-8s\n",
			"NAME",
			"INTERNAL-NET",
			"PUBLIC-IP",
			"STATUS",
			"AGE",
		)
		fmt.Printf("%-14s  %-14s  %-16s  %-12s  %-8s\n",
			"----",
			"------------",
			"---------",
			"------",
			"---",
		)

		for _, g := range gateways {
			internalNet := "-"
			if strings.TrimSpace(g.Spec.InternalVirtualNetwork) != "" {
				internalNet = strings.TrimSpace(g.Spec.InternalVirtualNetwork)
			}
			publicIP := "-"
			if strings.TrimSpace(g.Spec.BindPublicIpAddress) != "" {
				publicIP = strings.TrimSpace(g.Spec.BindPublicIpAddress)
			}
			status := "-"
			if g.Status != nil && g.Status.Status != nil && strings.TrimSpace(*g.Status.Status) != "" {
				status = strings.TrimSpace(*g.Status.Status)
			}

			fmt.Printf("%-14s  %-14s  %-16s  %-12s  %-8s\n",
				g.Metadata.Name,
				internalNet,
				publicIP,
				status,
				formatServerAge(g.Status),
			)
		}
		return nil

	case "json":
		data, _ := json.Marshal(gateways)
		fmt.Println(string(data))
		return nil

	case "yaml":
		data, err := yaml.Marshal(gateways)
		if err != nil {
			return fmt.Errorf("failed to marshal gateways to YAML: %w", err)
		}
		fmt.Print(string(data))
		return nil

	default:
		return fmt.Errorf("output style must be text/json/yaml")
	}
}

func init() {
	rootCmd.AddCommand(getCmd)
	getCmd.Flags().StringVarP(&labelSelector, "selector", "l", "", "Label selector (e.g., key=value)")
	getCmd.Flags().StringVarP(&getManifestFile, "file", "f", "", "Manifest file, URL, or - for stdin")
	getCmd.Flags().BoolVarP(&getServerShowAll, "all", "a", false, "server は managedBy を含め、image はノード別一覧、volume は kind フィルターなしで全件表示する")
	getCmd.Flags().BoolVarP(&getResourceDownload, "download", "d", false, "vpngateway の VPN クライアント設定ファイル (.ovpn) / kubernetesengine の管理者kubeconfig ($HOME/.kube/config) をダウンロードする")
}
