package agentstream

import (
	"context"
	"os"
	"sync/atomic"
	"time"

	"github.com/runos-official/nodeagent/backend"
	"github.com/runos-official/nodeagent/commons"
	"github.com/runos-official/nodeagent/k8s"
	"github.com/runos-official/nodeagent/l2sec"
	"github.com/runos-official/nodeagent/roslog"
	"github.com/runos-official/nodeagent/version"
)

// heartbeatRequest is the wire payload of a node agent heartbeat. Nodeward
// decodes exactly these field names in instructions/node_agent_heartbeat.go, so
// a rename here silently changes what Nodeward stores.
//
// RolesKnown tells Nodeward whether isCp/isWorker come from a fresh read of the
// node object (true) or are carried from the last known values (false). Nodeward
// must not demote a node on a heartbeat whose roles are carried. An agent older
// than v1.8.0-rc.16 omits the field, and Nodeward reads an absent field as true,
// which is the behaviour those agents already had.
type heartbeatRequest struct {
	ExternalIpAddress string `json:"externalIpAddress"`
	IsCp              bool   `json:"isCp"`
	IsWorker          bool   `json:"isWorker"`
	Status            string `json:"status"`
	Version           string `json:"version"`
	RolesKnown        bool   `json:"rolesKnown"`
}

// heartbeatMessageType is the wire type of a node agent heartbeat.
const heartbeatMessageType = "NodeAgentHeartbeatToServer"

const nodeAgentHeartbeatInterval = 5 * time.Second

// maxConsecutiveHeartbeatFailures ends the connection, so the agent dials again.
const maxConsecutiveHeartbeatFailures = 10

// heartbeatReplyTimeout is how long one heartbeat waits for its answer.
const heartbeatReplyTimeout = 10 * time.Second

// heartbeatFailureLimit is the shortest time in which heartbeats that get no
// answer end the connection.
const heartbeatFailureLimit = maxConsecutiveHeartbeatFailures * heartbeatReplyTimeout

// streamKeptUntil is the time, in Unix nanoseconds, until which failed heartbeats
// do not end the connection. See keepStream.
var streamKeptUntil atomic.Int64

// heartbeatUnanswered says that the last heartbeat got no answer. A stream does
// not move then: the server may be away, or it deletes this node and answers its
// heartbeats no more.
var heartbeatUnanswered atomic.Bool

// keepStream keeps the connection open for d although heartbeats fail.
//
// Nodeward does not answer the heartbeats of a node from the moment that its
// delete is accepted, and it takes the uninstall reply only on the connection that
// carried the request. Without this, the agent ends that connection after ten
// unanswered heartbeats, and a reply that waits is lost (FCR 4063). A connection
// that breaks for another reason still ends at once.
func keepStream(d time.Duration) {
	streamKeptUntil.Store(time.Now().Add(d).UnixNano())
}

// heartbeatNodeState is the Kubernetes part of one heartbeat: the roles and the
// status of this node.
func heartbeatNodeState() k8s.RoleSnapshot {
	if !k8s.KubernetesFilesPresent() {
		// Kubernetes is not installed. That IS a fresh, local fact, so the
		// roles are known: this node holds no role.
		return k8s.RoleSnapshot{Status: "not_installed", RolesKnown: true}
	}

	node := k8s.NodeRoleSnapshot()
	// An installed node has a role. A reading with no role must not make
	// Nodeward remove the roles that it holds.
	if !node.IsCp && !node.IsWorker {
		node.RolesKnown = false
	}
	return node
}

// NodeAgentHeartbeat sends a single heartbeat to Nodeward with the node's
// current role, status and version, and returns any send/decode error.
func NodeAgentHeartbeat() error {
	roslog.D("Sending heartbeat to nodeagent")

	externalIp := nodeExternalIP.current()

	node := heartbeatNodeState()

	heartbeatRequestJsonB64, err := commons.JSONB64Encode(heartbeatRequest{
		ExternalIpAddress: externalIp,
		IsCp:              node.IsCp,
		IsWorker:          node.IsWorker,
		Status:            node.Status,
		Version:           version.Version,
		RolesKnown:        node.RolesKnown,
	})

	if err != nil {
		roslog.E("Error encoding heartbeat request", err)
		return err
	}

	requestMsg := &l2sec.FromNodeAgent{
		JsonB64: heartbeatRequestJsonB64, // No data needed
		Type:    heartbeatMessageType,
	}

	// Send the request and wait for a response with a timeout
	response, err := SendAndWaitForResponseWithTimeout(requestMsg, heartbeatReplyTimeout)
	if err != nil {
		roslog.E("Error communicating with RunOS servers", err)
		return err
	}

	type HeartbeatResponse struct {
		IsHealthy bool   `json:"isHealthy"`
		Message   string `json:"message"`
	}

	var heartbeatResponse HeartbeatResponse

	if err := commons.JSONB64Decode(response.JsonB64, &heartbeatResponse); err != nil {
		roslog.E("Error decoding heartbeat response", err)
		return err
	}

	if !heartbeatResponse.IsHealthy {
		roslog.W("NodeAgentHeartbeat response is not healthy", nil, "message", heartbeatResponse.Message)
		return nil
	}

	return nil
}

func rebootDetector() {
	const rebootFlagPath = "/tmp/node_agent_running"

	// Check if the file exists
	_, err := os.Stat(rebootFlagPath)
	if os.IsNotExist(err) {
		// An expired certificate is silent: the dial makes no connection
		// and the agent's expired reporter owns the line.
		if err := backend.AddNodelog(2, "RebootDetected", "A system reboot or startup has been detected"); err != nil && !backend.IsCertificateExpired(err) {
			roslog.E("Error adding nodelog", err)
		}

		// Create the file to mark that we're running
		if err := os.WriteFile(rebootFlagPath, []byte(time.Now().String()), 0644); err != nil {
			roslog.E("Error creating reboot detector file", err)
		}
	}
}

// StartNodeAgentHeartbeatManager runs the heartbeat loop on a 5s ticker until
// ctx is cancelled, dropping the VIP and ultimately returning after too many
// consecutive failures. It returns a channel closed when the loop exits.
func StartNodeAgentHeartbeatManager(ctx context.Context) chan struct{} {
	done := make(chan struct{})

	go func() {
		ticker := time.NewTicker(nodeAgentHeartbeatInterval)
		defer ticker.Stop()
		defer close(done)

		roslog.I("Starting agent heartbeat manager")

		runHeartbeats(ctx, ticker.C, func() error {
			rebootDetector()
			return NodeAgentHeartbeat()
		})
	}()

	return done
}

// runHeartbeats sends one heartbeat for each tick. It returns when ctx ends, or
// after too many failures in a row while nothing keeps the stream.
func runHeartbeats(ctx context.Context, ticks <-chan time.Time, beat func() error) {
	consecutiveFailures := 0
	heartbeatUnanswered.Store(false)
	for {
		select {
		case <-ticks:
			err := beat()
			heartbeatUnanswered.Store(err != nil)
			if err == nil {
				consecutiveFailures = 0
				continue
			}
			consecutiveFailures++
			roslog.E("Heartbeat error", err, "consecutive_failures", consecutiveFailures)
			if consecutiveFailures < maxConsecutiveHeartbeatFailures {
				continue
			}
			if time.Now().UnixNano() < streamKeptUntil.Load() {
				roslog.I("The connection stays open for the uninstall reply", "failures", consecutiveFailures)
				continue
			}
			roslog.W("Max consecutive heartbeat failures reached, triggering agent restart", nil, "failures", consecutiveFailures)
			return
		case <-ctx.Done():
			roslog.I("Heartbeat manager shutting down")
			return
		}
	}
}
