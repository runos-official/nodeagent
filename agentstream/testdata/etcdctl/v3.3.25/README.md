# etcdctl 3.3.25 captures

etcdctl 3.3.25 is the version of the Ubuntu 22.04 `etcd-client` package. These
outputs come from the etcdctl 3.3.25 release binary against an etcd 3.6.15
server, both from the etcd GitHub releases (checksums checked), on 2026-12-01.
The server ran without TLS on a local test port; the endpoint in the output is
rewritten to the client endpoint the upgrade handler uses, and the cluster,
member and leader ids are replaced with fixed numbers.

With `ETCDCTL_API=3` in the environment:

- `endpoint_status.out`: `etcdctl --endpoints=<endpoint> --dial-timeout=5s
  --command-timeout=30s --write-out=json endpoint status`.
- `snapshot_status.out`: `etcdctl --write-out=json snapshot status <file>` on
  the file that `etcdctl --endpoints=<endpoint> --dial-timeout=5s
  --command-timeout=5m0s snapshot save <file>` wrote from the same server.

Without `ETCDCTL_API`, the same etcdctl uses API v2 and answers both
`endpoint status` and `snapshot status` with `Incorrect Usage.`
