package controller

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// runMTUFixScript は、現在の MTU を返す偽の ip コマンドを PATH の先頭に置いて MTU 修正スクリプトを実行し、
// スクリプトが MTU を変更するために呼んだ ip コマンドの引数（呼ばれなければ空文字列）を返す。
func runMTUFixScript(currentMTU int) string {
	GinkgoHelper()
	dir := GinkgoT().TempDir()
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
	Expect(os.WriteFile(filepath.Join(dir, "ip"), []byte(fakeIP), 0o755)).To(Succeed())
	script := filepath.Join(dir, "fix.sh")
	Expect(os.WriteFile(script, []byte(kubernetesEngineNodeMTUFixScript("10.0.0.5")), 0o755)).To(Succeed())

	cmd := exec.Command("/bin/sh", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), "スクリプトの実行に失敗: %s", out)

	b, _ := os.ReadFile(log)
	return strings.TrimSpace(string(b))
}

var _ = Describe("kubernetesEngineNodeMTUFixScript", func() {
	It("MTU が目標値以下なら、MTU を引き上げない", func() {
		Expect(runMTUFixScript(1442)).To(BeEmpty(), "MTU 1442 は変更してはならない")
	})

	It("MTU が目標値より大きければ、1450 に引き下げる", func() {
		Expect(runMTUFixScript(1500)).To(Equal("link set dev ens4 mtu 1450"))
	})
})
