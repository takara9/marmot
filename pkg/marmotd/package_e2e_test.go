package marmotd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMarmotdBuildSynchronizesVersionBeforeBuild(t *testing.T) {
	repoRoot := findRepoRootForTest(t)

	for _, build := range []struct {
		name string
		dir  string
		args []string
	}{
		{name: "root", dir: repoRoot, args: []string{"-n", "marmotd"}},
		{name: "direct", dir: filepath.Join(repoRoot, "cmd", "marmotd"), args: []string{"-n"}},
	} {
		t.Run(build.name, func(t *testing.T) {
			cmd := exec.Command("make", build.args...)
			cmd.Dir = build.dir
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("make %v failed: %v\n%s", build.args, err, output)
			}

			buildPlan := string(output)
			syncIndex := strings.Index(buildPlan, "cp ../../TAG ../../pkg/marmotd/version.txt")
			buildIndex := strings.Index(buildPlan, "go build")
			if syncIndex < 0 || buildIndex < 0 || syncIndex > buildIndex {
				t.Fatalf("marmotd version sync must precede go build:\n%s", buildPlan)
			}
		})
	}
}

func TestDebPackageIncludesGatewayAssets(t *testing.T) {
	if os.Getenv("MARMOT_RUN_PACKAGE_E2E") != "1" {
		t.Skip("set MARMOT_RUN_PACKAGE_E2E=1 to run deb packaging e2e test")
	}
	if _, err := exec.LookPath("dpkg-deb"); err != nil {
		t.Skip("dpkg-deb command not found")
	}
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make command not found")
	}

	repoRoot := findRepoRootForTest(t)
	cmd := exec.Command("make", "package")
	cmd.Dir = repoRoot
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("make package failed: %v\n%s", err, string(output))
	}

	tagBytes, err := os.ReadFile(filepath.Join(repoRoot, "TAG"))
	if err != nil {
		t.Fatalf("ReadFile(TAG) failed: %v", err)
	}
	debPath := filepath.Join(repoRoot, "dist", "marmot_v"+strings.TrimSpace(string(tagBytes))+"_amd64.deb")
	if _, err := os.Stat(debPath); err != nil {
		t.Fatalf("built deb not found: %v", err)
	}

	listOut, err := exec.Command("dpkg-deb", "-c", debPath).CombinedOutput()
	if err != nil {
		t.Fatalf("dpkg-deb -c failed: %v\n%s", err, string(listOut))
	}
	listText := string(listOut)
	for _, want := range []string{
		"./usr/local/marmot/marmot-lb-agent",
		"./usr/local/marmot/mke-lb-controller",
		"./usr/local/marmot/gateway-playbooks/gateway-iptables.yaml.tmpl",
		"./usr/local/marmot/gateway-playbooks/load-balancer-haproxy.yaml.tmpl",
		"./usr/local/marmot/gateway-playbooks/network-load-balancer-iptables.yaml.tmpl",
		"./usr/local/marmot/gateway-playbooks/vpn-gateway-openvpn.yaml.tmpl",
		"./var/lib/marmot/ansible-playbooks/templates/",
		"./etc/marmot/keys/",
	} {
		if !strings.Contains(listText, want) {
			t.Fatalf("package listing missing %q\n%s", want, listText)
		}
	}

	controlDir := t.TempDir()
	controlOut, err := exec.Command("dpkg-deb", "-e", debPath, controlDir).CombinedOutput()
	if err != nil {
		t.Fatalf("dpkg-deb -e failed: %v\n%s", err, string(controlOut))
	}
	postinstBytes, err := os.ReadFile(filepath.Join(controlDir, "postinst"))
	if err != nil {
		t.Fatalf("ReadFile(postinst) failed: %v", err)
	}
	postinst := string(postinstBytes)
	for _, want := range []string{
		"/var/lib/marmot/ansible-playbooks",
		"ssh-keygen -t rsa -b 4096",
		"/usr/local/marmot/gateway-playbooks",
	} {
		if !strings.Contains(postinst, want) {
			t.Fatalf("postinst missing %q\n%s", want, postinst)
		}
	}
}

func TestPostinstMigratesManagementDNSACLIdempotently(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 command not found")
	}
	repoRoot := findRepoRootForTest(t)
	postinst, err := os.ReadFile(filepath.Join(repoRoot, "tools", "deb", "postinst"))
	if err != nil {
		t.Fatalf("ReadFile(postinst) failed: %v", err)
	}
	const startMarker = "python3 - \"${CONFIG_FILE}\" <<'PY'\n"
	start := strings.Index(string(postinst), startMarker)
	if start < 0 {
		t.Fatal("postinst management DNS ACL migration not found")
	}
	start += len(startMarker)
	end := strings.Index(string(postinst[start:]), "\nPY\n")
	if end < 0 {
		t.Fatal("postinst management DNS ACL migration terminator not found")
	}
	migration := string(postinst[start : start+end])

	configPath := filepath.Join(t.TempDir(), "marmotd.json")
	configContents := `{"management_network_acl_allow":[{"description":"apt-cacher-ng","cidr":"10.245.0.1/32","protocol":"tcp","port":3142}]}`
	if err := os.WriteFile(configPath, []byte(configContents), 0600); err != nil {
		t.Fatalf("WriteFile(config) failed: %v", err)
	}
	for range 2 {
		cmd := exec.Command(python, "-c", migration, configPath)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run postinst migration failed: %v\n%s", err, output)
		}
	}

	configBytes, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("ReadFile(config) failed: %v", err)
	}
	var config struct {
		ManagementNetworkACLAllow []ManagementNetworkACLAllowEntry `json:"management_network_acl_allow"`
	}
	if err := json.Unmarshal(configBytes, &config); err != nil {
		t.Fatalf("Unmarshal(config) failed: %v", err)
	}
	if len(config.ManagementNetworkACLAllow) != 3 {
		t.Fatalf("management_network_acl_allow has %d entries, want 3", len(config.ManagementNetworkACLAllow))
	}
	if entry := config.ManagementNetworkACLAllow[0]; entry.Description != "apt-cacher-ng" || entry.Port != 3142 {
		t.Fatalf("existing ACL was not preserved: %+v", entry)
	}
	proxyEntry := config.ManagementNetworkACLAllow[1]
	if proxyEntry.Description != "apt-cacher-ng" || proxyEntry.CIDR != "10.245.0.1/32" || proxyEntry.Protocol != "tcp" || proxyEntry.Port != 3142 {
		t.Fatalf("migrated APT proxy ACL = %+v", proxyEntry)
	}
	dnsEntry := config.ManagementNetworkACLAllow[2]
	if dnsEntry.Description != "dns" || dnsEntry.CIDR != "10.245.0.1/32" || dnsEntry.Protocol != "udp" || dnsEntry.Port != 53 {
		t.Fatalf("migrated DNS ACL = %+v", dnsEntry)
	}
}

func findRepoRootForTest(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd() failed: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("repository root not found from %s", wd)
	return ""
}
