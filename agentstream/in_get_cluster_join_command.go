package agentstream

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/runos-official/nodeagent/commons"
	pb "github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
)

const (
	// GetClusterJoinCommandRequestType is the instruction type requesting a kubeadm join command.
	GetClusterJoinCommandRequestType = "GET_CLUSTER_JOIN_CMD"
	// GetClusterJoinCommandResponseType is the response type carrying the join command.
	GetClusterJoinCommandResponseType = "CLUSTER_JOIN_CMD"
)

type getClusterJoinCommandRequest struct {
	AsCp bool `json:"asCp"`
}

type getClusterJoinCommandResponse struct {
	JoinCmd       string `json:"joinCmd"`
	EncryptionKey string `json:"encryptionKey,omitempty"`
}

// HandleGetClusterJoinCommand returns a kubeadm join command for the requesting
// node, including the control-plane certificate key when joining as a control plane.
func HandleGetClusterJoinCommand(instruction *pb.ToNodeAgent) (*pb.FromNodeAgent, error) {
	roslog.I("Executing HandleGetClusterJoinCommand")
	jsonData, err := base64.StdEncoding.DecodeString(instruction.JsonB64)
	if err != nil {
		roslog.E("Error decoding JSON payload", err)
		return nil, err
	}

	var request getClusterJoinCommandRequest
	if err := json.Unmarshal(jsonData, &request); err != nil {
		roslog.E("Error unmarshalling JSON payload", err)
		return nil, err
	}

	response := getClusterJoinCommandResponse{
		//JoinCmd: joinCmd,
	}

	//var joinCmd string
	if request.AsCp {
		// The certificate upload runs with the cluster's kubeadm configuration (see getCertKey).
		// A control plane that joined has none unless the join wrote one. Say so, so the
		// caller does not read a missing file as a network fault (FCR 1095).
		if _, statErr := os.Stat(kubeadmConfigPath); statErr != nil {
			return nil, fmt.Errorf("this control plane has no %s, so it cannot upload the control-plane certificates for a join: %v", kubeadmConfigPath, statErr)
		}
		response.JoinCmd = getClusterJoinCommandAsCp()
		if response.JoinCmd == "" {
			return nil, fmt.Errorf("could not upload the control-plane certificates or generate a join command")
		}
		response.EncryptionKey = getEncryptionKey()
		if response.EncryptionKey == "" {
			return nil, fmt.Errorf("could not read the control-plane encryption key")
		}
		//joinCmd = getClusterJoinCommandAsCp()
	} else {
		response.JoinCmd = getMinJoinCommand()
		if response.JoinCmd == "" {
			return nil, fmt.Errorf("could not generate a worker join command")
		}
		//joinCmd = getMinJoinCommand()
	}
	//response := getClusterJoinCommandResponse{
	//	JoinCmd: joinCmd,
	//}

	responseJson, err := json.Marshal(response)
	if err != nil {
		roslog.E("Error marshalling response JSON", err)
		return nil, err
	}
	responseJsonB64 := base64.StdEncoding.EncodeToString(responseJson)

	return &pb.FromNodeAgent{
		JsonB64: responseJsonB64,
		Type:    GetClusterJoinCommandResponseType,
	}, nil
}

// GetClusterJoinCommandAsCp
// kubeadm join <control-plane-endpoint>:6443 --token <token> --discovery-token-ca-cert-hash sha256:<hash> --control-plane --certificate-key <key>
func getClusterJoinCommandAsCp() string {
	join := getMinJoinCommand()
	key := getCertKey()
	if join == "" || key == "" {
		return ""
	}
	return join + " --control-plane --certificate-key " + key
}

// GetClusterJoinCommandAsWorker
// kubeadm join cp:6443 --token <token> --discovery-token-ca-cert-hash sha256:<hash>
func getClusterJoinCommandAsWorker() string {
	return getMinJoinCommand()
}

func getMinJoinCommand() string {
	cmd := "kubeadm token create --print-join-command"
	out, err := exec.Command("/bin/sh", "-c", cmd).Output()
	if err != nil {
		roslog.E("Error getting machine id", err)
		return ""
	}
	return strings.TrimSpace(string(out))
}

func getEncryptionKey() string {
	data, err := commons.ExecuteDirectCommandGetResponse("cat", false, "/etc/kubernetes/enc/key.txt")
	if err != nil {
		roslog.E("Error getting admin.conf", err)
		return ""
	}
	return *data
}

// certKeyPath caches the key this node last uploaded the cluster certificates with. A variable
// rather than a constant so the tests can point it at a temporary directory.
var certKeyPath = "/etc/kubernetes/enc/cert-upload-key.txt"
var kubeadmConfigPath = "/etc/kubernetes/kubeadm-config.yaml"

// certKeyReuseWindow is how long a cached key is reused. Comfortably inside kubeadm's own two-hour
// expiry on the uploaded Secret, so a key handed out at the start of the window is still valid
// when the joiner uses it, and short enough that a key does not live on the disk indefinitely.
const certKeyReuseWindow = 60 * time.Minute

// certKeyMu serialises the upload on THIS node, so two joins arriving together cannot interleave
// the read-generate-upload sequence and end up with different keys.
var certKeyMu sync.Mutex

// certUploadTimeout bounds the kubeadm certificate upload. A test that runs a
// stand-in for kubeadm raises it, because a busy machine can start a process late.
var certUploadTimeout = 8 * time.Second

// getCertKey uploads the cluster certificates and returns the key needed to download them.
//
// THE KEY IS STABLE FOR A WINDOW, and that is the fix for the control-plane join race (goal 23,
// F5). `kubeadm init phase upload-certs --upload-certs` generates a FRESH key on every call and
// re-encrypts the kubeadm-certs Secret with it, so a second control-plane join starting while the
// first was still downloading invalidated the key the first had been handed:
//
//	error execution phase control-plane-prepare/download-certs: error downloading certs:
//	  error decoding secret data with provided key: cipher: message authentication failed
//
// Reproduced on one cluster 2026-08-12 and again on a second cluster the same day, forty seconds
// apart. Passing an explicit --certificate-key makes the upload IDEMPOTENT: two joins are handed
// the same key, the second upload re-encrypts with the key the first is already using, and both
// decrypt. That removes the race rather than narrowing its window, which is what a check alone
// can do.
func getCertKey() string {
	certKeyMu.Lock()
	defer certKeyMu.Unlock()

	key := readCachedCertKey()
	if key == "" {
		generated, err := newCertKey()
		if err != nil {
			roslog.E("Error generating certificate key", err)
			return ""
		}
		key = generated
	}

	// Re-uploaded every time, not only when the key is new: it refreshes the Secret's expiry and
	// restores it if something else has since overwritten it.
	// kubeadm rejects --config together with --certificate-key. Put the stable
	// key in a private, short-lived copy of the cluster's InitConfiguration.
	body, err := os.ReadFile(kubeadmConfigPath)
	if err != nil {
		roslog.E("Error reading kubeadm cluster configuration", err)
		return ""
	}
	const marker = "kind: InitConfiguration\n"
	if !strings.Contains(string(body), marker) {
		roslog.E("Kubeadm cluster configuration has no InitConfiguration", fmt.Errorf("missing InitConfiguration"))
		return ""
	}
	withKey := strings.Replace(string(body), marker, marker+"certificateKey: "+key+"\n", 1)
	tmp, err := os.CreateTemp(filepath.Dir(kubeadmConfigPath), ".runos-kubeadm-upload-*.yaml")
	if err != nil {
		roslog.E("Error creating private kubeadm configuration", err)
		return ""
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		roslog.E("Error protecting private kubeadm configuration", err)
		return ""
	}
	if _, err := tmp.WriteString(withKey); err != nil {
		tmp.Close()
		roslog.E("Error writing private kubeadm configuration", err)
		return ""
	}
	if err := tmp.Close(); err != nil {
		roslog.E("Error closing private kubeadm configuration", err)
		return ""
	}

	ctx, cancel := context.WithTimeout(context.Background(), certUploadTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubeadm", "init", "phase", "upload-certs", "--upload-certs",
		"--config="+tmp.Name(), "--skip-certificate-key-print")
	if _, err := cmd.Output(); err != nil {
		roslog.E("Error uploading cluster certificates", err)
		return ""
	}

	if err := os.MkdirAll(filepath.Dir(certKeyPath), 0o700); err == nil {
		if err := os.WriteFile(certKeyPath, []byte(key), 0o600); err != nil {
			// Not fatal: the join can still proceed with the key in hand. It only means the NEXT
			// join generates a fresh one, which is the old behaviour.
			roslog.W("Could not cache the certificate key; the next join will generate a new one", err)
		}
	}

	return key
}

// readCachedCertKey returns the cached key while it is still inside the reuse window, or "".
func readCachedCertKey() string {
	info, err := os.Stat(certKeyPath)
	if err != nil || time.Since(info.ModTime()) > certKeyReuseWindow {
		return ""
	}
	body, err := os.ReadFile(certKeyPath)
	if err != nil {
		return ""
	}
	key := strings.TrimSpace(string(body))
	// 32 bytes as hex. Anything else is not a key kubeadm will accept, so treat it as absent
	// rather than passing it on and failing the join with a confusing error.
	if len(key) != 64 {
		return ""
	}
	return key
}

// newCertKey generates the 32-byte AES key kubeadm encrypts the certificate Secret with.
func newCertKey() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
