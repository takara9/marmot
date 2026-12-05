package controller

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func runMTUFixScript(t *testing.T, currentMTU int) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	fakeIP := `#!/bin/sh
if [ "$1" = "-o" ] && [ "$2" = "-4" ]; then
  echo "2: ens4    inet 10.0.0.5/24 brd 10.0.0.255 scope global ens4"
elif [ "$1" = "-o" ] && [ "$2" = "link" ]; then
  echo "2: ens4: <BROADCAST,MULTICAST,UP> mtu ` + strconv.Itoa(currentMTU) + ` qdisc fq_codel state UP"
else
  echo "$@" >> ` + log + `
fi
`
	if err := os.WriteFile(filepath.Join(dir, "ip"), []byte(fakeIP), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "fix.sh")
	if err := os.WriteFile(script, []byte(kubernetesEngineNodeMTUFixScript("10.0.0.5")), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v: %s", err, out)
	}
	b, _ := os.ReadFile(log)
	return strings.TrimSpace(string(b))
}

func TestKubernetesEngineNodeMTUFixScriptDoesNotRaiseMTU(t *testing.T) {
	if got := runMTUFixScript(t, 1442); got != "" {
		t.Fatalf("MTU 1442 must not be changed, got call: %q", got)
	}
}

func TestKubernetesEngineNodeMTUFixScriptLowersMTU(t *testing.T) {
	if got := runMTUFixScript(t, 1500); got != "link set dev ens4 mtu 1450" {
		t.Fatalf("unexpected call: %q", got)
	}
}
