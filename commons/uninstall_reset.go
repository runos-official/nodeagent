package commons

// kubeadmResetCommand resets Kubernetes, when kubeadm is there.
const kubeadmResetCommand = "if command -v kubeadm >/dev/null 2>&1; then timeout -k 10 120 kubeadm reset -f; fi"

func resetCutInCleanup(string, error) bool { return false }

func kubernetesStoppedCommand(string) string { return "exit 1" }

func resetFailure(_ string, err error, _ func() bool) string {
	if err == nil {
		return ""
	}
	return "kubeadm reset"
}
