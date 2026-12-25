package k8s

import (
	"bytes"
	"context"
	"fmt"
	"github.com/runos-official/nodeagent/roslog"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"os"
	"os/exec"
	"strings"
	"time"
)

// KubectlPath is the kubectl program. It is a variable, so that a test can run
// a stand-in.
var KubectlPath = "/usr/bin/kubectl"

const (
	adminKubeconfig = "/etc/kubernetes/admin.conf"
	// kubectlCacheDir holds what kubectl keeps between calls about the API of the
	// cluster. It is lost at a reboot, and kubectl then asks again.
	kubectlCacheDir = "/run/runos/kubectl-cache"
)

// proxyVariables tell a program how to leave the node.
var proxyVariables = []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy"}

// kubectlEnv is the whole environment of kubectl. It does not pass on the
// environment of the agent, because kubectl reads preferences and switches from
// it and from the home folder, and these can change what a request does although
// its arguments are checked. KUBERC=off leaves the preferences file unread. The
// proxy variables stay as the node has them: a node can need them, or the
// exception in them, to reach its API server.
func kubectlEnv() []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"KUBECONFIG=" + adminKubeconfig,
		"KUBERC=off",
		"KUBECACHEDIR=" + kubectlCacheDir,
	}
	for _, name := range proxyVariables {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// IsNodeReady reports whether the local node is Ready in the Kubernetes API.
func IsNodeReady() bool {
	// Check if /etc/kubernetes/admin.conf exists, else use /etc/kubernetes/kubelet.conf
	var k8sCredsFile string
	if _, err := os.Stat("/etc/kubernetes/admin.conf"); err == nil {
		k8sCredsFile = "/etc/kubernetes/admin.conf"
	} else {
		k8sCredsFile = "/etc/kubernetes/kubelet.conf"
	}
	config, err := clientcmd.BuildConfigFromFlags("", k8sCredsFile)
	if err != nil {
		roslog.E("Error building kubeconfig", err)
		return false
	}

	// create the clientset
	clientset, err := kubernetes.NewForConfig(config)
	if err != nil {
		roslog.E("Error setting kubeconfig", err)
		return false
	}

	// Define the context
	ctx := context.Background()

	// System hostname
	hostname, err := os.Hostname()
	if err != nil {
		roslog.E("Error getting hostname", err)
		return false
	}

	// Get the node
	node, err := clientset.CoreV1().Nodes().Get(ctx, hostname, metav1.GetOptions{})
	if err != nil {
		roslog.E("Error Getting node info", err)
		return false
	}

	var ready bool
	for _, condition := range node.Status.Conditions {
		if condition.Type == corev1.NodeReady && condition.Status == corev1.ConditionTrue {
			ready = true
			break
		}
	}

	return ready
}

// ApplyYamlResourceFile writes the manifest to a unique temp file and applies it
// with kubectl. A unique temp path (os.CreateTemp) is required because APPLY_CR
// and APPLY_OPERATOR run concurrently across the worker pool; a constant path
// would let concurrent applies corrupt each other's manifest. The temp file is
// removed on return. Returns an error (rather than panicking) so callers can
// surface the failure through the normal handler error path.
func ApplyYamlResourceFile(file []byte) error {
	// Write the YAML content to a unique temp file so concurrent applies
	// (5 workers) cannot clobber each other.
	tmpFile, err := os.CreateTemp("", "runos_apply_*.yaml")
	if err != nil {
		return fmt.Errorf("failed to create temp YAML file: %v", err)
	}
	outputPath := tmpFile.Name()
	defer os.Remove(outputPath)

	// Write to the handle os.CreateTemp already opened (mode 0600). Avoids a
	// redundant os.WriteFile that would relax the file to 0644.
	if _, err := tmpFile.Write(file); err != nil {
		tmpFile.Close()
		return fmt.Errorf("failed to write YAML file: %v", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close YAML file: %v", err)
	}

	cmd := exec.Command(KubectlPath, "apply", "-f", outputPath)
	cmd.Env = kubectlEnv()
	// The stdout of the agent is its log, and program output does not belong there.
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	facts := []any{"objects", manifestObjects(file), "manifestBytes", len(file)}
	if err := cmd.Run(); err != nil {
		roslog.E("kubectl apply failed", err, append(facts, "reason", refusalReason(stderr.String()), "errorBytes", stderr.Len())...)
		return fmt.Errorf("failed to apply YAML file with kubectl: %v", err)
	}
	roslog.I("kubectl apply done", facts...)
	return nil
}

// DeleteCR deletes a namespaced custom resource via the dynamic client. Returns
// an error (rather than panicking) so callers can surface the failure through
// the normal handler error path.
func DeleteCR(group string, version string, resource string, namespace string, resourceName string) error {
	// Path to the kubeconfig file
	kubeconfig := "/etc/kubernetes/admin.conf"
	config, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		roslog.E("Failed to load kubeconfig", err)
		return fmt.Errorf("failed to load kubeconfig: %w", err)
	}

	// Create a dynamic client
	dynamicClient, err := dynamic.NewForConfig(config)
	if err != nil {
		roslog.E("Failed to create dynamic client", err)
		return fmt.Errorf("failed to create dynamic client: %w", err)
	}

	// Define the GroupVersionResource for the Custom Resource
	gvr := schema.GroupVersionResource{
		Group:    group,    // Replace with your CRD's API group
		Version:  version,  // Replace with your CRD's version
		Resource: resource, // Plural name from the CRD
	}

	// Delete the resource
	err = dynamicClient.Resource(gvr).Namespace(namespace).Delete(context.TODO(), resourceName, metav1.DeleteOptions{})
	if err != nil {
		roslog.E("Failed to delete resource", err)
		return fmt.Errorf("failed to delete resource: %w", err)
	}

	roslog.I("Resource deleted successfully")
	return nil
}

// RunKubectlCommand runs kubectl with the given arguments against the local
// admin kubeconfig and returns its combined output.
func RunKubectlCommand(kubectlArgs []string) (string, error) {
	cmd := exec.Command(KubectlPath, kubectlArgs...)
	cmd.Env = kubectlEnv()

	target := describeKubectl(kubectlArgs)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// Run the kubectl command
	err := cmd.Run()
	if err != nil {
		return "", &kubectlError{target: target, cause: err, stderr: stderr.String()}
	}

	roslog.I("kubectl done", append(target.facts(), "answerBytes", stdout.Len())...)
	return stdout.String(), nil
}

// InstallHelmChart installs the given Helm chart (HTTP or OCI repo) into the
// namespace and returns the helm command output.
func InstallHelmChart(repoURL, myRepoName, myChartName, chartName, namespace, valuesURL, version string) (string, error) {
	return withHelmRelease(namespace, myChartName, func(r *helmRelease, until time.Time) (string, error) {
		if err := r.waitForHelmLock(namespace, myChartName, until); err != nil {
			return "", err
		}
		// Check if this is an OCI-based chart
		if strings.HasPrefix(repoURL, "oci://") {
			return handleOCIBasedChartInstall(repoURL, myChartName, chartName, namespace, valuesURL, version)
		}

		// Handle traditional repository-based charts
		return handleTraditionalChartInstall(repoURL, myRepoName, myChartName, chartName, namespace, valuesURL, version)
	})
}

// helmInstallArgs assembles the argument slice for a `helm upgrade --install`
// invocation. It is a pure helper so the argument shape can be unit-tested
// without shelling out to helm. The optional --values and --version flags are
// only appended when their corresponding inputs are non-empty.
func helmInstallArgs(releaseName, chartRef, namespace, valuesURL, version string) []string {
	args := []string{
		"upgrade",
		"--install",
		releaseName,
		chartRef,
		"--create-namespace",
		"--namespace", namespace,
	}

	// Add values URL if provided
	if valuesURL != "" {
		args = append(args, "--values", valuesURL)
	}

	// Add version flag if provided
	if version != "" {
		args = append(args, "--version", version)
	}

	return args
}

func handleOCIBasedChartInstall(ociURL, releaseName, chartName, namespace, valuesURL, version string) (string, error) {
	kubeConfigPath := "/etc/kubernetes/admin.conf"

	// Build the full OCI chart reference
	fullChartRef := fmt.Sprintf("%s/%s", ociURL, chartName)

	// Create upgrade/install command for OCI
	args := helmInstallArgs(releaseName, fullChartRef, namespace, valuesURL, version)

	// Execute helm upgrade --install command
	installCmd := exec.Command("helm", args...)
	installCmd.Env = append(os.Environ(), fmt.Sprintf("KUBECONFIG=%s", kubeConfigPath))

	var stdout, stderr bytes.Buffer
	installCmd.Stdout = &stdout
	installCmd.Stderr = &stderr

	facts := chartFacts(ociURL, releaseName, chartName, namespace, version)
	roslog.I("helm install starts", facts...)

	err := installCmd.Run()
	if err != nil {
		return stderr.String(), fmt.Errorf("failed to install OCI helm chart: %v", err)
	}

	roslog.I("helm install done", append(facts, "answerBytes", stdout.Len())...)
	return stdout.String(), nil
}

func handleTraditionalChartInstall(repoURL, myRepoName, myChartName, chartName, namespace, valuesURL, version string) (string, error) {
	kubeConfigPath := "/etc/kubernetes/admin.conf"

	// Add the Helm repository
	addRepoCmd := exec.Command("helm", "repo", "add", myRepoName, repoURL, "--force-update")
	addRepoCmd.Env = append(os.Environ(), fmt.Sprintf("KUBECONFIG=%s", kubeConfigPath))

	var addRepoStdout, addRepoStderr bytes.Buffer
	addRepoCmd.Stdout = &addRepoStdout
	addRepoCmd.Stderr = &addRepoStderr

	facts := chartFacts(repoURL, myChartName, chartName, namespace, version)
	roslog.I("helm install starts", facts...)

	err := addRepoCmd.Run()
	if err != nil {
		return addRepoStderr.String(), fmt.Errorf("failed to add helm repo: %v", err)
	}

	// Update Helm repositories
	updateRepoCmd := exec.Command("helm", "repo", "update")
	updateRepoCmd.Env = append(os.Environ(), fmt.Sprintf("KUBECONFIG=%s", kubeConfigPath))

	var updateRepoStdout, updateRepoStderr bytes.Buffer
	updateRepoCmd.Stdout = &updateRepoStdout
	updateRepoCmd.Stderr = &updateRepoStderr

	err = updateRepoCmd.Run()
	if err != nil {
		return updateRepoStderr.String(), fmt.Errorf("failed to update helm repos: %v", err)
	}

	// Create upgrade/install command
	args := helmInstallArgs(myChartName, fmt.Sprintf("%s/%s", myRepoName, chartName), namespace, valuesURL, version)

	// Execute helm upgrade --install command
	installCmd := exec.Command("helm", args...)
	installCmd.Env = append(os.Environ(), fmt.Sprintf("KUBECONFIG=%s", kubeConfigPath))

	var stdout, stderr bytes.Buffer
	installCmd.Stdout = &stdout
	installCmd.Stderr = &stderr

	err = installCmd.Run()
	if err != nil {
		return stderr.String(), fmt.Errorf("failed to install helm chart: %v", err)
	}

	roslog.I("helm install done", append(facts, "answerBytes", stdout.Len())...)
	return stdout.String(), nil
}

// UninstallHelmChart uninstalls the named Helm release from the namespace and
// returns the helm command output.
func UninstallHelmChart(myRepoName, myChartName, namespace string) (string, error) {
	return withHelmRelease(namespace, myChartName, func(*helmRelease, time.Time) (string, error) {
		return uninstallHelmChart(myRepoName, myChartName, namespace)
	})
}

func uninstallHelmChart(myRepoName, myChartName, namespace string) (string, error) {
	kubeConfigPath := "/etc/kubernetes/admin.conf"

	// Create uninstall command
	args := []string{
		"uninstall",
		myChartName,
		"--namespace", namespace,
	}

	// Execute helm uninstall command
	uninstallCmd := exec.Command("helm", args...)
	uninstallCmd.Env = append(os.Environ(), fmt.Sprintf("KUBECONFIG=%s", kubeConfigPath))

	var stdout, stderr bytes.Buffer
	uninstallCmd.Stdout = &stdout
	uninstallCmd.Stderr = &stderr

	err := uninstallCmd.Run()
	if err != nil {
		return stderr.String(), fmt.Errorf("failed to uninstall helm chart: %v", err)
	}

	// Only remove repository for traditional repos (skip for OCI)
	if myRepoName != "" {
		removeRepoCmd := exec.Command("helm", "repo", "remove", myRepoName)
		removeRepoCmd.Env = append(os.Environ(), fmt.Sprintf("KUBECONFIG=%s", kubeConfigPath))

		var removeStdout, removeStderr bytes.Buffer
		removeRepoCmd.Stdout = &removeStdout
		removeRepoCmd.Stderr = &removeStderr

		err = removeRepoCmd.Run()
		if err != nil {
			return removeStderr.String(), fmt.Errorf("failed to remove helm repo: %v", err)
		}
	}

	roslog.I("helm uninstall done", "release", plainName(myChartName), "namespace", plainName(namespace), "answerBytes", stdout.Len())
	return stdout.String(), nil
}
