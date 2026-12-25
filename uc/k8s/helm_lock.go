package k8s

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/runos-official/nodeagent/roslog"
)

// helmLockStale is how old an operation of a release may be before its lock is
// taken for a left one. RunOS runs helm without --wait, so an operation only
// waits for its hooks, 5 minutes at most before and 5 minutes after.
const helmLockStale = 10 * time.Minute

const helmLockPoll = 5 * time.Second

// Tests replace them.
var (
	helmSleep = time.Sleep
	helmNow   = time.Now
)

// helmReleases holds one slot for each release: this agent runs one helm
// operation on a release at a time. A caller that gave up and asks again waits
// for the first operation, which still runs.
var helmReleases sync.Map

func withHelmRelease(namespace, release string, run func() (string, error)) (string, error) {
	value, _ := helmReleases.LoadOrStore(namespace+"/"+release, make(chan struct{}, 1))
	slot := value.(chan struct{})
	select {
	case slot <- struct{}{}:
	case <-time.After(helmLockStale):
		return "", fmt.Errorf("another helm operation on release %s still runs on this node", release)
	}
	defer func() { <-slot }()
	return run()
}

type helmStatus struct {
	Version int `json:"version"`
	Info    struct {
		Status       string `json:"status"`
		LastDeployed string `json:"last_deployed"`
	} `json:"info"`
}

// pendingHelmStatus reads the last revision of a release. ok is false when it
// is not pending, and also when helm gives no answer: the install that follows
// then reports the fault itself.
func pendingHelmStatus(namespace, release string) (status helmStatus, ok bool) {
	cmd := exec.Command("helm", "status", release, "--namespace", namespace, "--output", "json")
	cmd.Env = append(os.Environ(), "KUBECONFIG="+adminKubeconfig)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return status, false
	}
	if err := json.Unmarshal(stdout.Bytes(), &status); err != nil {
		return status, false
	}
	return status, strings.HasPrefix(status.Info.Status, "pending-")
}

// waitForHelmLock returns when no operation holds the release any more. helm
// marks a revision as pending while it works on it and refuses every other
// operation. A helm that was killed leaves that mark for ever. So a mark that
// is older than any operation can be is removed, and with it only the record of
// that one revision: the objects of the release stay, and the next install
// takes them over.
func waitForHelmLock(namespace, release string) error {
	start := helmNow()
	for {
		status, pending := pendingHelmStatus(namespace, release)
		if !pending {
			return nil
		}
		waited := helmNow().Sub(start)
		began, err := time.Parse(time.RFC3339Nano, status.Info.LastDeployed)
		if waited < helmLockStale && (err != nil || helmNow().Sub(began) < helmLockStale) {
			helmSleep(helmLockPoll)
			continue
		}
		roslog.W("helm release is locked by an operation that ended without a result; the lock is removed", nil,
			"release", plainName(release), "namespace", plainName(namespace), "revision", status.Version, "status", plainName(status.Info.Status))
		// The status is part of the selector, so a revision that ended since the read stays.
		_, err = RunKubectlCommand([]string{"delete", "secrets", "-n", namespace, "-l",
			fmt.Sprintf("owner=helm,name=%s,version=%d,status=%s", release, status.Version, status.Info.Status)})
		if err != nil {
			return fmt.Errorf("release %s is locked by a helm operation that ended without a result, and the lock cannot be removed: %w", release, err)
		}
		return nil
	}
}
