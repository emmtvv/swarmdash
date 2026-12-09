package admin

import "testing"

func TestBuildAgentTLSConfigModes(t *testing.T) {
	c, ca, err := buildAgentTLSConfig(Config{ClusterSecret: "s"})
	if err != nil || c == nil || ca {
		t.Fatalf("default: cfg=%v ca=%v err=%v, want derived TLS", c, ca, err)
	}
	c, _, err = buildAgentTLSConfig(Config{ClusterSecret: "s", AgentInsecureHTTP: true})
	if err != nil || c != nil {
		t.Fatalf("insecure opt-in: cfg=%v err=%v, want plain HTTP", c, err)
	}
	if _, _, err := buildAgentTLSConfig(Config{ClusterSecret: "s", AgentTLSCertFile: "a.crt"}); err == nil {
		t.Fatal("partial CA config accepted, want error")
	}
	if _, _, err := buildAgentTLSConfig(Config{
		ClusterSecret: "s", AgentInsecureHTTP: true,
		AgentTLSCertFile: "a", AgentTLSKeyFile: "b", AgentTLSCAFile: "c",
	}); err == nil {
		t.Fatal("CA config plus insecure accepted, want error")
	}
}

func TestAgentAuthHeaderCAMode(t *testing.T) {
	s := &Server{cfg: Config{ClusterSecret: "s"}}
	if got := s.agentAuthHeader().Get("Authorization"); got != "Bearer s" {
		t.Fatalf("Authorization = %q, want bearer secret", got)
	}
	s.agentCATLS = true
	if got := s.agentAuthHeader().Get("Authorization"); got != "" {
		t.Fatalf("CA mode sent Authorization %q, want none", got)
	}
}
