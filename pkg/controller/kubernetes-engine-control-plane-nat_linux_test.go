package controller

import (
	"errors"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("KubernetesEngineControlPlaneNAT", func() {
	var (
		origRunIPTables     = controlPlaneRunIPTables
		origRunSysctl       = controlPlaneRunSysctl
		origWriteFile       = controlPlaneWriteFile
		origEnableIPForward = controlPlaneEnableIPForward
	)

	// iptables / sysctl などの関数変数を退避し、各テストの終了後に元へ戻す
	AfterEach(func() {
		controlPlaneRunIPTables = origRunIPTables
		controlPlaneRunSysctl = origRunSysctl
		controlPlaneWriteFile = origWriteFile
		controlPlaneEnableIPForward = origEnableIPForward
	})

	It("不正な入力を拒否する", func() {
		Expect(EnsureKubernetesEngineControlPlaneNAT("", "172.16.90.100", 6443)).To(HaveOccurred())
		Expect(EnsureKubernetesEngineControlPlaneNAT("not-an-ip", "172.16.90.100", 6443)).To(HaveOccurred())
		Expect(EnsureKubernetesEngineControlPlaneNAT("203.0.113.10", "not-an-ip", 6443)).To(HaveOccurred())
		Expect(EnsureKubernetesEngineControlPlaneNAT("203.0.113.10", "172.16.90.100", 0)).To(HaveOccurred())
	})

	It("ip_forward を有効にし、ルールがなければ DNAT / MASQUERADE のルールを追加する", func() {
		var iptablesCalls [][]string
		controlPlaneEnableIPForward = func() error { return nil }
		controlPlaneRunIPTables = func(args ...string) ([]byte, error) {
			iptablesCalls = append(iptablesCalls, append([]string(nil), args...))
			for _, a := range args {
				if a == "-C" {
					// -C（確認）は常に「ルールなし」を返し、-A（追加）が実行されるようにする。
					return nil, errors.New("rule not found")
				}
			}
			return nil, nil
		}

		Expect(EnsureKubernetesEngineControlPlaneNAT("203.0.113.10", "172.16.90.100", 6443)).To(Succeed())

		var sawPreroutingCheck, sawPreroutingAdd, sawOutputCheck, sawOutputAdd, sawMasqCheck, sawMasqAdd bool
		for _, call := range iptablesCalls {
			joined := strings.Join(call, " ")
			switch {
			case strings.Contains(joined, "-C") && strings.Contains(joined, "PREROUTING"):
				sawPreroutingCheck = true
			case strings.Contains(joined, "-A") && strings.Contains(joined, "PREROUTING"):
				sawPreroutingAdd = true
			case strings.Contains(joined, "-C") && strings.Contains(joined, "OUTPUT"):
				sawOutputCheck = true
			case strings.Contains(joined, "-A") && strings.Contains(joined, "OUTPUT"):
				sawOutputAdd = true
			case strings.Contains(joined, "-C") && strings.Contains(joined, "POSTROUTING"):
				sawMasqCheck = true
			case strings.Contains(joined, "-A") && strings.Contains(joined, "POSTROUTING"):
				sawMasqAdd = true
			}
		}
		Expect(sawPreroutingCheck).To(BeTrue())
		Expect(sawPreroutingAdd).To(BeTrue())
		Expect(sawOutputCheck).To(BeTrue())
		Expect(sawOutputAdd).To(BeTrue())
		Expect(sawMasqCheck).To(BeTrue())
		Expect(sawMasqAdd).To(BeTrue())
	})

	It("すでに存在するルールは追加しない（冪等）", func() {
		controlPlaneEnableIPForward = func() error { return nil }
		var addCalled bool
		controlPlaneRunIPTables = func(args ...string) ([]byte, error) {
			for _, a := range args {
				if a == "-A" {
					addCalled = true
				}
			}
			// -C が成功する（ルールが既に存在する）。
			return nil, nil
		}

		Expect(EnsureKubernetesEngineControlPlaneNAT("203.0.113.10", "172.16.90.100", 6443)).To(Succeed())
		Expect(addCalled).To(BeFalse())
	})

	It("既存の DNAT / MASQUERADE のルールを、追加と逆の順序で削除する", func() {
		var deleteChains []string
		controlPlaneRunIPTables = func(args ...string) ([]byte, error) {
			for i, a := range args {
				if a == "-D" && i+1 < len(args) {
					deleteChains = append(deleteChains, args[i+1])
				}
			}
			// -C が成功する（ルールが存在する）ため、-D（削除）が試行される。
			return nil, nil
		}

		Expect(RemoveKubernetesEngineControlPlaneNAT("203.0.113.10", "172.16.90.100", 6443)).To(Succeed())
		Expect(deleteChains).To(Equal([]string{"POSTROUTING", "OUTPUT", "PREROUTING"}))
	})

	It("すでに存在しないルールは削除しない", func() {
		var deleteCalled bool
		controlPlaneRunIPTables = func(args ...string) ([]byte, error) {
			for _, a := range args {
				if a == "-D" {
					deleteCalled = true
				}
			}
			// -C は常に失敗する（ルールが存在しない）。
			return nil, errors.New("rule not found")
		}

		Expect(RemoveKubernetesEngineControlPlaneNAT("203.0.113.10", "172.16.90.100", 6443)).To(Succeed())
		Expect(deleteCalled).To(BeFalse())
	})

	It("net.ipv4.ip_forward=1 を永続化して適用する", func() {
		var writtenPath string
		var writtenData []byte
		var writtenMode os.FileMode
		var sysctlArgs []string
		controlPlaneWriteFile = func(path string, data []byte, mode os.FileMode) error {
			writtenPath = path
			writtenData = data
			writtenMode = mode
			return nil
		}
		controlPlaneRunSysctl = func(args ...string) ([]byte, error) {
			sysctlArgs = append([]string(nil), args...)
			return nil, nil
		}

		Expect(enableControlPlaneIPForward()).To(Succeed())
		Expect(writtenPath).To(Equal(controlPlaneSysctlConfPath))
		Expect(string(writtenData)).To(Equal("net.ipv4.ip_forward=1\n"))
		Expect(writtenMode).To(Equal(os.FileMode(0o644)))
		Expect(sysctlArgs).To(Equal([]string{"-w", "net.ipv4.ip_forward=1"}))
	})
})
