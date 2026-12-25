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
// taken for a left one. The installs of this file run helm without --wait, so
// an operation waits for its hooks only, 5 minutes at most before and 5
// minutes after, and applies its objects in between. The Cilium scripts of the
// platform use --wait and can take longer. They do not come through here, and
// no install through here names their release.
const helmLockStale = 12 * time.Minute

// helmWait is how long an install waits for another operation on its release.
// It is short on purpose: the caller gives an install 150 seconds or more in
// all, and a waiting install holds one of the few instruction workers. The
// caller tries again after the error.
const helmWait = time.Minute

const helmLockPoll = 5 * time.Second

// Tests replace them.
var (
	helmSleep = time.Sleep
	helmNow   = time.Now
)

// helmRelease is what this agent knows about one release.
type helmRelease struct {
	// slot is held while a helm operation of this agent runs on the release. A
	// caller that gave up and asks again waits for the first operation, which
	// still runs.
	slot chan struct{}
	// The operation of another helm that this agent saw first at seenAt. Only
	// the holder of the slot uses these.
	seen   helmStatus
	seenAt time.Time
}

var helmReleases sync.Map

// withHelmRelease runs one helm operation on a release at a time.
func withHelmRelease(namespace, release string, run func(r *helmRelease, until time.Time) (string, error)) (string, error) {
	value, _ := helmReleases.LoadOrStore(namespace+"/"+release, &helmRelease{slot: make(chan struct{}, 1)})
	r := value.(*helmRelease)
	until := helmNow().Add(helmWait)
	for {
		select {
		case r.slot <- struct{}{}:
			defer func() { <-r.slot }()
			return run(r, until)
		default:
		}
		if !helmNow().Before(until) {
			return "", fmt.Errorf("release %s is busy: an earlier helm operation of this node on it still runs; try again when it has ended", release)
		}
		helmSleep(time.Second)
	}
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

// startOf is when the pending operation began: the time that helm wrote, or the
// time when this agent saw it first, whichever is earlier. The second one also
// lets a lock age whose clock was ahead.
func (r *helmRelease) startOf(status helmStatus) time.Time {
	if r.seen != status {
		r.seen, r.seenAt = status, helmNow()
	}
	if began, err := time.Parse(time.RFC3339Nano, status.Info.LastDeployed); err == nil && began.Before(r.seenAt) {
		return began
	}
	return r.seenAt
}

// waitForHelmLock returns when no operation holds the release any more. helm
// marks a revision as pending while it works on it and refuses every other
// operation. A helm that was killed leaves that mark for ever. So a mark that
// is older than any operation can be is removed, and with it only the record of
// that one revision: the objects of the release stay, and the next install
// takes them over. A younger mark is waited for until the given time, and then
// the error says when a new try removes it.
func (r *helmRelease) waitForHelmLock(namespace, release string, until time.Time) error {
	for {
		status, pending := pendingHelmStatus(namespace, release)
		if !pending {
			r.seen = helmStatus{}
			return nil
		}
		began := r.startOf(status)
		stale := began.Add(helmLockStale)
		if helmNow().Before(stale) {
			if !helmNow().Before(until) {
				return fmt.Errorf("release %s is busy: a helm operation (%s, revision %d) began at %s and has no result yet; try again when it has ended, or after %s, when its lock counts as left behind and is removed",
					release, status.Info.Status, status.Version, began.UTC().Format(time.RFC3339), stale.UTC().Format(time.RFC3339))
			}
			helmSleep(helmLockPoll)
			continue
		}
		roslog.W("helm release is locked by an operation that ended without a result; the lock is removed", nil,
			"release", plainName(release), "namespace", plainName(namespace), "revision", status.Version, "status", plainName(status.Info.Status))
		// The status is part of the selector, so a revision that ended since the read stays.
		_, err := RunKubectlCommand([]string{"delete", "secrets", "-n", namespace, "-l",
			fmt.Sprintf("owner=helm,name=%s,version=%d,status=%s", release, status.Version, status.Info.Status)})
		if err != nil {
			return fmt.Errorf("release %s is locked by a helm operation that ended without a result, and the lock cannot be removed: %w", release, err)
		}
		return nil
	}
}
