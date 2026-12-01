# etcdctl captures

Captured on 2026-12-01 on a lab control plane of a one-node RunOS cluster
(Kubernetes 1.35.9, etcd server 3.6.15 from the kubeadm static pod, host
`etcdctl` 3.4.30 from the Ubuntu 24.04 `etcd-client` package), with the
commands and flags that the upgrade handler runs:

- `endpoint_status.out`: `etcdctl --endpoints=https://127.0.0.1:2379
  --cacert=... --cert=.../server.crt --key=.../server.key --dial-timeout=5s
  --command-timeout=30s --write-out=json endpoint status`.
  The cluster id, member id and leader id are replaced with fixed numbers.
- `snapshot_status.out`: `etcdctl --write-out=json snapshot status <file>` on
  the snapshot that `etcdctl ... snapshot save <file>` wrote from the same
  member a moment later.

`expected.json` holds the values read from the two outputs on the node.
