# Hardening

## Admin ↔ agent transport

Agents expose their node's Docker daemon to admin, so whoever can talk to
an agent effectively has root on that node. Admin and agent pick one of
three transport modes at startup; both sides must agree on it.

| Mode | How to select | Wire | Credential on agents |
|---|---|---|---|
| **Zero-config TLS** (default) | nothing to set | TLS 1.3, both sides pin keys derived from `SWARMDASH_CLUSTER_SECRET` | the cluster secret |
| **CA mTLS** (recommended for production) | `--tls-cert/--tls-key/--tls-ca` on agent, `--agent-tls-cert/--agent-tls-key/--agent-tls-ca` on admin | mTLS against your own CA | an agent server cert + `ca.crt` only |
| **Plain HTTP** (legacy) | `SWARMDASH_AGENT_INSECURE_HTTP=true` on **both** admin and agent | cleartext, bearer secret on every request | the cluster secret |

- **Zero-config TLS** needs no setup: admin and every agent derive the same
  two Ed25519 keys from the cluster secret, so the traffic is encrypted
  and mutually authenticated, and the secret itself never crosses the
  network. A connection from anything that doesn't know the secret fails
  in the TLS handshake, before any HTTP handler runs. What it doesn't
  change: every node holds the cluster secret, so root on any one node
  (worker included) is enough to command every agent in the cluster.
- **CA mTLS** removes that. `swarmdash tls init` (or `make tls`) generates
  a CA plus an agent server cert and an admin client cert. In this mode
  the client certificate *is* the credential: admin sends no bearer
  secret, and agents ignore it, so **remove `SWARMDASH_CLUSTER_SECRET`
  from the agent service** (the agent prints a reminder if it's still
  set). A compromised worker then holds only `agent.key`, which is
  issued for server auth: it can't open a client connection to another
  agent. Admin still needs the cluster secret, since it keys at-rest
  encryption (see below). Keep `ca.key` off the cluster entirely.
  Leaf certs are valid for 1y; renew them before they expire with
  `swarmdash tls renew` (or `make tls-renew`), which reissues agent/admin
  certs from the existing CA without touching the CA itself, so already-
  distributed `ca.crt` copies stay valid. Only re-run `tls init` for a new
  cluster — it mints a brand new CA and invalidates every certificate
  issued from the old one.
- **Plain HTTP** is the pre-2.0 default, kept only to talk to agents you
  haven't upgraded yet. The agent logs a warning on every start in this
  mode.
- Misconfiguration fails at startup instead of degrading: setting only
  some of the three TLS flags, or combining them with
  `SWARMDASH_AGENT_INSECURE_HTTP`, is an error, and a TLS mismatch between
  admin and an agent shows up as that node's agent being unreachable,
  never as a fallback to HTTP.
- **Restrict who can reach the agent port.** The agent is on the host
  network at `:8871` on every node (that's how admin reaches each node by
  its swarm address). TLS keeps unauthenticated clients out, but there is
  no reason for anything except the manager nodes to reach it: firewall
  `8871/tcp` to the managers' addresses (the same ones allowed to reach
  `2377/tcp`), and/or bind it to the cluster interface with
  `--listen <node-ip>:8871` on multi-homed hosts.

### Upgrading from 1.x

1.x agents serve plain HTTP and 1.x admin dials them over HTTP, so a 2.x
admin can't reach a 1.x agent (or the reverse) until both run the same
mode. Either upgrade both services together (`docker stack deploy` with
the new image; nodes are unreachable from admin for the few seconds the
rollout takes), or roll in two steps: set
`SWARMDASH_AGENT_INSECURE_HTTP=true` on both services, upgrade, then
remove it from both and redeploy. Deployments that already used
`tls init` keep working unchanged; drop `SWARMDASH_CLUSTER_SECRET` from
the agent service afterwards.

Things that commonly go wrong:

- **The new image has to be on every node.** `make deploy` builds
  `swarmdash:latest` on the manager it runs on; other nodes keep whatever
  `swarmdash:latest` they had. Push the image to a registry every node
  pulls from (or `docker save | ssh <node> docker load`), otherwise those
  nodes keep running a 1.x agent that admin can no longer reach.
- **Never remove the cluster secret from admin, and never replace it with a
  fresh value.** Admin always needs it: it encrypts stored credentials
  and keys the agent TLS. Only the *agent* drops it, and only in CA mode.
  If admin logs `SWARMDASH_CLUSTER_SECRET is not the one this data was
  encrypted with` at startup, put the previous value back on admin and
  every agent; recover it from `docker service inspect swarmdash_agent`
  or the `.PreviousSpec` of either service if `.env` no longer has it.
- **The agent must be on the host network.** `connection refused` on
  `<node-ip>:8871` in admin's log while the agent logs `agent listening`
  means the agent service isn't attached to the built-in `host` network
  (deployed from something other than `deploy/stack.yml`). Remove the
  service and redeploy the stack.

## Other settings

- HTTPS for the admin UI itself: `--ui-tls-cert`/`--ui-tls-key`.
- Running admin behind a reverse proxy (Traefik, nginx, a cloud load
  balancer, ...) that terminates TLS: set `--trusted-proxies` to the
  proxy's address (or its CIDR, if it isn't fixed - e.g. a Kubernetes
  Service's pod subnet), comma-separated for more than one. Without it,
  every request looks like it comes from the proxy - the same address for
  every client - which collapses the per-IP request limiter and the
  (username, IP) login lockout onto one shared bucket instead of one per
  real client, and cookies never get the `Secure` attribute because admin
  can't tell the original connection was HTTPS. `--trusted-proxies` fixes
  both: it's what gates `X-Forwarded-For` (client IP) and
  `X-Forwarded-Proto` (scheme) being trusted at all, so only set it to
  addresses that are actually the proxy - trusting an address a client
  could spoof reopens the same spoofing hole the flag exists to close.
- Cluster secret as a Docker secret: [deploy/stack.yml](../deploy/stack.yml)
  passes it as a plain environment variable by default (see that file's
  top comment for the tradeoff). Every `SWARMDASH_*` value admin/agent
  read also has a `_FILE`-suffixed variant that reads from a mounted file
  (see [../internal/secretenv](../internal/secretenv)), so
  `SWARMDASH_CLUSTER_SECRET_FILE=/run/secrets/cluster_secret` works with no
  code changes - `make cluster-secret` creates the Docker secret, then
  uncomment the matching sections in `deploy/stack.yml` ("Optional:
  cluster secret as a Docker secret").
- First login: on a fresh install admin creates a single bootstrap
  account with a random password printed once to its log (or the value of
  `SWARMDASH_ADMIN_PASSWORD`), and that account must set its own password
  before anything else is reachable. Settings → General can require
  two-factor for every local account.
- Rotating the cluster secret: registry passwords, GitOps auth tokens,
  stack deploy variables, and the SSO client secret are all encrypted at rest with a key derived from
  `SWARMDASH_CLUSTER_SECRET` (see [../internal/admin/crypto.go](../internal/admin/crypto.go)).
  Changing that value and redeploying, on its own, makes every one of those
  permanently undecryptable — there's nothing to rotate the *encryption*
  key independently of the shared bearer secret. Run
  `swarmdash rotate-cluster-secret --old-secret=<current> --new-secret=<next>`
  (pointed at the same `--storage-driver`/`--data-dir` or `--mongo-*` admin
  uses) to re-encrypt them under the new secret *before* rolling
  `SWARMDASH_CLUSTER_SECRET` out to admin/agent — see the command's
  `--help` for the full sequence. Safe to re-run if it's interrupted
  partway through.
- Storage: all admin state (users, sessions, audit log, tokens, registry
  credentials, gitops stacks, ...) persists through one of two backends,
  chosen with `--storage-driver`/`SWARMDASH_STORAGE_DRIVER`:
  - `local` (the default) stores everything in a SQLite database file
    (`swarmdash.db`, plus its `-wal`/`-shm` sidecar files while admin is
    running) under a directory set with `--data-dir`/`SWARMDASH_DATA_DIR`
    (defaults to `./data`) — no external database needed, and it's a single
    file to back up (`cp -r` the whole data dir, or `sqlite3 .backup` while
    it's running). The schema is applied automatically on first start and
    upgraded automatically by later swarmdash versions - see "Local storage
    schema migrations" below. The tradeoff: state lives on that one
    container/host's disk, so only a single admin replica may point at a
    given data directory at a time. [../deploy/stack.yml](../deploy/stack.yml)
    pins `SWARMDASH_STORAGE_DRIVER=mongo` explicitly rather than relying on
    this default, since it bundles its own `mongo` service.
  - `mongo` stores everything in MongoDB instead. Either set
    `--mongo-uri`/`SWARMDASH_MONGO_URI` directly (`_FILE` suffix also
    works, Docker-secret style), or leave it unset and configure the
    discrete parts it's built from instead — `--mongo-host`/
    `SWARMDASH_MONGO_HOST` (default `localhost`), `--mongo-port`/
    `SWARMDASH_MONGO_PORT` (default `27017`), `--mongo-username`/
    `SWARMDASH_MONGO_USERNAME`, `--mongo-password`/`SWARMDASH_MONGO_PASSWORD`
    (username/password both support the `_FILE` convention, so each can be
    its own Docker secret), `--mongo-auth-source`/
    `SWARMDASH_MONGO_AUTH_SOURCE` (defaults to `admin` once a username is
    set), and `--mongo-params`/`SWARMDASH_MONGO_PARAMS` for anything else
    (e.g. `replicaSet=rs0`). `--mongo-database`/`SWARMDASH_MONGO_DATABASE`
    (defaults to `swarmdash`) selects the working database either way. See
    [../deploy/stack.yml](../deploy/stack.yml) for the discrete-parts form in
    practice. Because state isn't pinned to a single admin container's
    local disk, running more than one admin replica for HA is just a
    matter of raising `deploy.replicas` — every replica talks to the same
    MongoDB deployment (and the reason to reach for `mongo` at all). Point
    all replicas at a MongoDB replica set (not a single standalone node) if
    you actually want MongoDB itself to be HA too.

## Local storage schema migrations

`--storage-driver local` applies its schema with plain, forward-only SQL
migration files embedded in the binary
([../internal/store/migrations](../internal/store/migrations)) — no separate
migration tool or manual step. Every time `admin` starts against a data
directory, it runs whichever `NNNN_description.sql` files haven't been
recorded yet, in order, each in its own transaction, and records them in a
`schema_migrations` table so they're never re-applied. Concretely, this
means:

- Upgrading swarmdash (new binary, same `--data-dir`) picks up any new
  migrations that version shipped automatically on next start - there's no
  separate `swarmdash migrate` command to remember to run.
- There are no down migrations. Rolling an upgrade back means restoring the
  data directory from a backup taken before the upgrade, not running the
  new binary's migrations in reverse - the usual tradeoff for a
  forward-only migration story, same as most embedded-SQLite apps.
- This only matters for `local`; MongoDB's collections are schemaless, so
  `--storage-driver mongo` has no equivalent migration step to run.
