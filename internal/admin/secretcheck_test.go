package admin

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"swarmdash/internal/store"
)

func TestCheckClusterSecret(t *testing.T) {
	st := newTestStore(t)
	enc, err := encryptWithKey(deriveEncKey("old-secret"), "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutRegistryCredential(store.RegistryCredential{Server: "reg.example", Username: "u", PasswordEnc: enc}); err != nil {
		t.Fatal(err)
	}

	run := func(secret string) string {
		var buf bytes.Buffer
		s := &Server{cfg: Config{ClusterSecret: secret}, store: st, log: slog.New(slog.NewTextHandler(&buf, nil))}
		s.checkClusterSecret()
		return buf.String()
	}

	if out := run("old-secret"); out != "" {
		t.Fatalf("right secret logged %q, want nothing", out)
	}
	if out := run("new-secret"); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "do NOT generate a new one") {
		t.Fatalf("wrong secret logged %q, want an ERROR with instructions", out)
	}
}
