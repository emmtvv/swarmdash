// Package agent implements the swarmdash "agent" mode: a small per-node
// daemon that exposes node-local Docker operations (exec, logs, stats) over
// HTTP to the admin process. It is deliberately dumb: all cluster-wide
// decisions (which node to talk to, auth of end users, etc.) live in admin.
package agent

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/docker/docker/client"

	"swarmdash/internal/dockerutil"
	"swarmdash/internal/httpx"
	"swarmdash/internal/pki"
)

type Config struct {
	ListenAddr    string
	DockerHost    string
	ClusterSecret string

	// TLSCertFile/TLSKeyFile/TLSCAFile select CA mode (see `swarmdash tls
	// init`): mTLS against that CA, and admin's client certificate is the
	// whole credential - ClusterSecret is then optional and ignored. All
	// three must be set together. When none are set, the agent serves
	// zero-config TLS keyed off ClusterSecret (pki.DerivedAgentServerConfig)
	// unless InsecureHTTP is set.
	TLSCertFile string
	TLSKeyFile  string
	TLSCAFile   string

	// InsecureHTTP serves plain HTTP with only the bearer secret, the
	// pre-2.0 default. Opt-in, for agents admin can't reach over TLS yet.
	InsecureHTTP bool

	// BackupDir holds this node's volume backups (see volume_backups.go);
	// empty disables them.
	BackupDir string
}

// Transport modes, chosen once by Config.Mode.
const (
	ModeDerivedTLS   = "tls"
	ModeCATLS        = "mtls-ca"
	ModeInsecureHTTP = "insecure-http"
)

// Mode validates the transport settings and says which mode they select.
// A partial CA configuration is an error rather than a silent fallback to
// a weaker mode.
func (c Config) Mode() (string, error) {
	n := 0
	for _, v := range []string{c.TLSCertFile, c.TLSKeyFile, c.TLSCAFile} {
		if v != "" {
			n++
		}
	}
	switch {
	case n == 3 && c.InsecureHTTP:
		return "", fmt.Errorf("--insecure-http conflicts with --tls-cert/--tls-key/--tls-ca: pick one")
	case n == 3:
		return ModeCATLS, nil
	case n > 0:
		return "", fmt.Errorf("--tls-cert, --tls-key and --tls-ca must be set together (got %d of 3)", n)
	case c.ClusterSecret == "":
		return "", fmt.Errorf("cluster secret is required: set SWARMDASH_CLUSTER_SECRET (or SWARMDASH_CLUSTER_SECRET_FILE) " +
			"to exactly the value admin has - copy it from `docker service inspect swarmdash_admin`, don't generate a new one. " +
			"Only in CA mTLS mode (--tls-cert/--tls-key/--tls-ca) does the agent run without it")
	case c.InsecureHTTP:
		return ModeInsecureHTTP, nil
	default:
		return ModeDerivedTLS, nil
	}
}

type Server struct {
	cfg    Config
	mode   string
	docker *client.Client
	log    *slog.Logger
	jobs   *volumeJobs
	// ctx is the agent's lifetime, which background volume jobs run
	// under (a job outlives the request that started it).
	ctx context.Context
}

func New(cfg Config, docker *client.Client) *Server {
	return &Server{
		cfg:    cfg,
		docker: docker,
		log:    slog.New(slog.NewTextHandler(os.Stdout, nil)).With("component", "agent"),
		jobs:   newVolumeJobs(cfg.BackupDir),
		ctx:    context.Background(),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.Handle("GET /v1/info", s.auth(http.HandlerFunc(s.handleInfo)))
	mux.Handle("GET /v1/containers/{id}/exec", s.auth(http.HandlerFunc(s.handleExec)))
	mux.Handle("GET /v1/containers/{id}/logs", s.auth(http.HandlerFunc(s.handleLogs)))
	mux.Handle("GET /v1/containers/{id}/logs/download", s.auth(http.HandlerFunc(s.handleLogsDownload)))
	mux.Handle("GET /v1/images", s.auth(http.HandlerFunc(s.handleImages)))
	mux.Handle("POST /v1/images/prune", s.auth(http.HandlerFunc(s.handleImagesPrune)))
	mux.Handle("GET /v1/volumes", s.auth(http.HandlerFunc(s.handleVolumes)))
	mux.Handle("POST /v1/volumes", s.auth(http.HandlerFunc(s.handleVolumeCreate)))
	mux.Handle("POST /v1/volumes/{name}/delete", s.auth(http.HandlerFunc(s.handleVolumeDelete)))
	mux.Handle("POST /v1/volumes/{name}/backup", s.auth(http.HandlerFunc(s.handleVolumeBackupStart)))
	mux.Handle("GET /v1/volume-backups", s.auth(http.HandlerFunc(s.handleVolumeBackups)))
	mux.Handle("POST /v1/volume-backups/upload", s.auth(http.HandlerFunc(s.handleVolumeBackupUpload)))
	mux.Handle("GET /v1/volume-backups/{id}/download", s.auth(http.HandlerFunc(s.handleVolumeBackupDownload)))
	mux.Handle("POST /v1/volume-backups/{id}/restore", s.auth(http.HandlerFunc(s.handleVolumeBackupRestore)))
	mux.Handle("POST /v1/volume-backups/{id}/delete", s.auth(http.HandlerFunc(s.handleVolumeBackupDelete)))
	mux.Handle("POST /v1/system/prune", s.auth(http.HandlerFunc(s.handleSystemPrune)))
	mux.Handle("POST /v1/containers/{id}/remove", s.auth(http.HandlerFunc(s.handleContainerRemove)))
	mux.Handle("GET /v1/containers/{id}/files", s.auth(http.HandlerFunc(s.handleListFiles)))
	mux.Handle("GET /v1/containers/{id}/files/download", s.auth(http.HandlerFunc(s.handleDownloadFile)))
	mux.Handle("GET /v1/containers/{id}/stats", s.auth(http.HandlerFunc(s.handleStats)))
	mux.Handle("GET /v1/stats/summary", s.auth(http.HandlerFunc(s.handleStatsSummary)))

	return s.logging(mux)
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	s.ctx = ctx
	if err := s.jobs.load(); err != nil {
		// Not fatal: exec/logs/stats don't need it. Backups report the
		// error themselves when they try to write.
		s.log.Warn("volume backups unavailable", "dir", s.cfg.BackupDir, "err", err)
	}
	s.warnRootless(ctx)

	srv := &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	mode, err := s.cfg.Mode()
	if err != nil {
		return err
	}
	s.mode = mode
	switch mode {
	case ModeCATLS:
		caPEM, err := os.ReadFile(s.cfg.TLSCAFile)
		if err != nil {
			return fmt.Errorf("read tls-ca: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return fmt.Errorf("no certificates found in %s", s.cfg.TLSCAFile)
		}
		cert, err := tls.LoadX509KeyPair(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("load agent certificate: %w", err)
		}
		srv.TLSConfig = &tls.Config{
			Certificates: []tls.Certificate{cert},
			ClientAuth:   tls.RequireAndVerifyClientCert,
			ClientCAs:    pool,
			MinVersion:   tls.VersionTLS12,
		}
	case ModeDerivedTLS:
		cfg, err := pki.DerivedAgentServerConfig(s.cfg.ClusterSecret)
		if err != nil {
			return fmt.Errorf("agent tls: %w", err)
		}
		srv.TLSConfig = cfg
	case ModeInsecureHTTP:
		s.log.Warn("serving plain HTTP: the cluster secret crosses the network in cleartext on every request; " +
			"unset SWARMDASH_AGENT_INSECURE_HTTP once admin is upgraded (see docs/hardening.md)")
	}

	errCh := make(chan error, 1)
	go func() {
		s.log.Info("agent listening", "addr", s.cfg.ListenAddr, "mode", mode)
		if srv.TLSConfig != nil {
			errCh <- srv.ListenAndServeTLS("", "")
		} else {
			errCh <- srv.ListenAndServe()
		}
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.mode == ModeCATLS {
			// The TLS handshake already required a client certificate
			// issued by the configured CA for client auth; that is the
			// credential; no shared secret is needed on this node.
			if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		token := bearerToken(r)
		if s.cfg.ClusterSecret == "" || !secretsEqual(token, s.cfg.ClusterSecret) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// secretsEqual compares two secrets in constant time, regardless of
// length: subtle.ConstantTimeCompare alone still branches on len(a) !=
// len(b) before comparing, letting a byte-at-a-time attacker infer the
// cluster secret's length from response timing (as with the plain `!=` this
// replaces) - hashing both to a fixed size first removes that leak too.
func secretsEqual(a, b string) bool {
	ah := sha256.Sum256([]byte(a))
	bh := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ah[:], bh[:]) == 1
}

func (s *Server) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		s.log.Debug("request", "method", r.Method, "path", r.URL.Path, "dur", time.Since(start))
	})
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && h[:len(prefix)] == prefix {
		return h[len(prefix):]
	}
	return ""
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) {
	info, err := s.docker.Info(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	rt := dockerutil.RuntimeFromInfo(info)
	httpx.WriteJSON(w, map[string]any{
		"name":            info.Name,
		"id":              info.ID,
		"server_version":  info.ServerVersion,
		"n_containers":    info.Containers,
		"n_containers_up": info.ContainersRunning,
		"rootless":        rt.Rootless,
		"cgroup_version":  rt.CgroupVersion,
	})
}

// warnRootless logs what a rootless Docker daemon on this node limits (see
// docs/rootless.md). Best effort: a failed `docker info` is just skipped.
func (s *Server) warnRootless(ctx context.Context) {
	info, err := s.docker.Info(ctx)
	if err != nil {
		return
	}
	rt := dockerutil.RuntimeFromInfo(info)
	if !rt.Rootless {
		return
	}
	s.log.Warn("docker daemon runs in rootless mode: overlay networks are unavailable, and admin can only reach this agent "+
		"if its listen port is forwarded to the host (see docs/rootless.md)", "listen", s.cfg.ListenAddr, "cgroup_version", rt.CgroupVersion)
	if rt.StatsUnavailable() {
		s.log.Warn("rootless docker without cgroup v2: container CPU/memory stats will be empty")
	}
}
