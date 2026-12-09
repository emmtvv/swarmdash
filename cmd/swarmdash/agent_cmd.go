package main

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/spf13/cobra"

	"swarmdash/internal/agent"
	"swarmdash/internal/dockerutil"
	"swarmdash/internal/secretenv"
)

func newAgentCmd() *cobra.Command {
	var (
		listenAddr string
		dockerHost string
		secret     string
		tlsCert    string
		tlsKey     string
		tlsCA      string
		backupDir  string
		insecure   bool
	)

	cmd := &cobra.Command{
		Use:   "agent",
		Short: "Run the per-node agent that exposes exec/logs/stats to admin",
		RunE: func(cmd *cobra.Command, args []string) error {
			if secret == "" {
				resolved, err := secretenv.Resolve("SWARMDASH_CLUSTER_SECRET")
				if err != nil {
					return fmt.Errorf("read cluster secret: %w", err)
				}
				secret = resolved
			}
			cfg := agent.Config{
				ListenAddr:    listenAddr,
				DockerHost:    dockerHost,
				ClusterSecret: secret,
				TLSCertFile:   tlsCert,
				TLSKeyFile:    tlsKey,
				TLSCAFile:     tlsCA,
				InsecureHTTP:  insecure,
				BackupDir:     backupDir,
			}
			// Fail before touching Docker on a bad transport config.
			mode, err := cfg.Mode()
			if err != nil {
				return err
			}
			if mode == agent.ModeCATLS && secret != "" {
				fmt.Fprintln(os.Stderr, "note: CA mTLS is configured, so this agent ignores the cluster secret - "+
					"remove SWARMDASH_CLUSTER_SECRET from the AGENT service only, so this node holds no shared credential. "+
					"Keep it on the admin service: admin always needs it (see docs/hardening.md)")
			}

			docker, err := dockerutil.New(dockerHost)
			if err != nil {
				return fmt.Errorf("connect to docker: %w", err)
			}
			defer docker.Close()

			if _, err := docker.Ping(cmd.Context()); err != nil {
				return fmt.Errorf("ping docker daemon: %w", err)
			}

			srv := agent.New(cfg, docker)

			ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer cancel()

			return srv.ListenAndServe(ctx)
		},
	}

	cmd.Flags().StringVar(&listenAddr, "listen", ":8871", "address to listen on")
	cmd.Flags().StringVar(&dockerHost, "docker-host", "", "docker daemon socket/URL (defaults to DOCKER_HOST or unix:///var/run/docker.sock)")
	cmd.Flags().StringVar(&secret, "cluster-secret", "", "shared secret authenticating admin -> agent requests and keying the default TLS; must equal admin's value (env SWARMDASH_CLUSTER_SECRET); not needed with --tls-cert/--tls-key/--tls-ca")
	cmd.Flags().StringVar(&tlsCert, "tls-cert", "", "agent server certificate (from `swarmdash tls init`); CA mTLS mode when set with --tls-key and --tls-ca")
	cmd.Flags().StringVar(&tlsKey, "tls-key", "", "agent server private key")
	cmd.Flags().StringVar(&tlsCA, "tls-ca", "", "CA certificate used to verify admin's client certificate")
	cmd.Flags().BoolVar(&insecure, "insecure-http", envBool("SWARMDASH_AGENT_INSECURE_HTTP"), "serve plain HTTP instead of TLS (legacy, pre-2.0 behaviour: the cluster secret crosses the network in cleartext; env SWARMDASH_AGENT_INSECURE_HTTP)")
	cmd.Flags().StringVar(&backupDir, "backup-dir", defaultBackupDir(), "directory volume backups are stored in on this node - mount a host directory here so they survive the agent container (env SWARMDASH_BACKUP_DIR; empty disables backups)")

	return cmd
}

// defaultBackupDir is --backup-dir's default: SWARMDASH_BACKUP_DIR when set
// (even to "", which disables backups), else the path deploy/stack.yml
// mounts a host directory at.
func defaultBackupDir() string {
	if v, ok := os.LookupEnv("SWARMDASH_BACKUP_DIR"); ok {
		return v
	}
	return "/var/lib/swarmdash/backups"
}

// envBool reads a boolean env var for a flag default; unset or
// unparseable means false.
func envBool(name string) bool {
	v, _ := strconv.ParseBool(os.Getenv(name))
	return v
}
