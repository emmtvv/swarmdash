package admin

import (
	"errors"

	"swarmdash/internal/store"
)

// ClusterSecretHelp is the one place that says what the cluster secret is
// for and what to do when it's missing or wrong; startup errors and logs
// point here rather than each improvising their own advice.
const ClusterSecretHelp = "admin always needs SWARMDASH_CLUSTER_SECRET: it encrypts registry passwords, GitOps tokens, " +
	"stack variables, the SSO client secret and two-factor secrets at rest, and keys the TLS to agents. " +
	"Use the SAME value as before and the same value on every agent - do NOT generate a new one, " +
	"or everything encrypted with the old one becomes unreadable. " +
	"Lost it? Look in `docker service inspect swarmdash_agent` or the .PreviousSpec of either service. " +
	"To change it deliberately, run `swarmdash rotate-cluster-secret` first (see docs/hardening.md)"

// checkClusterSecret tries the configured cluster secret against values
// already encrypted in the store and reports whether it is the one they
// were encrypted with. It doesn't stop admin from starting - with the old
// secret truly lost, starting with a new one and re-entering credentials
// is the only way forward - but it says so loudly instead of leaving it
// to surface later as scattered "decrypt" errors.
func (s *Server) checkClusterSecret() {
	var cts [][]byte
	if creds, err := s.store.ListRegistryCredentials(); err == nil {
		for _, c := range creds {
			cts = append(cts, c.PasswordEnc)
		}
	}
	if stacks, err := s.store.ListGitStacks(); err == nil {
		for _, g := range stacks {
			cts = append(cts, g.AuthTokenEnc)
		}
	}
	if users, err := s.store.ListUsers(); err == nil {
		for _, u := range users {
			cts = append(cts, u.TOTPSecretEnc)
		}
	}
	if cfg, err := s.store.GetSSOConfig(); err == nil {
		cts = append(cts, cfg.ClientSecretEnc)
	} else if !errors.Is(err, store.ErrNotFound) {
		s.log.Warn("cluster secret check: read sso config", "err", err)
	}

	ok, bad := 0, 0
	for _, ct := range cts {
		if len(ct) == 0 {
			continue
		}
		if _, err := s.decryptSecret(ct); err != nil {
			bad++
		} else {
			ok++
		}
	}
	switch {
	case bad > 0 && ok == 0:
		s.log.Error("SWARMDASH_CLUSTER_SECRET is not the one this data was encrypted with: none of the stored "+
			"credentials can be decrypted (registry logins, GitOps sync, SSO and two-factor codes will fail). "+
			"Put the previous value back on admin and every agent and redeploy. "+
			"If it's gone for good, re-enter those credentials; users with two-factor sign in with a recovery code "+
			"or have an admin reset it. "+ClusterSecretHelp, "undecryptable", bad)
	case bad > 0:
		s.log.Warn("some stored credentials can't be decrypted with the current SWARMDASH_CLUSTER_SECRET - "+
			"most likely an interrupted `swarmdash rotate-cluster-secret`: re-run it with the same --old-secret/--new-secret",
			"undecryptable", bad, "ok", ok)
	}
}
