package admin

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/docker/docker/api/types/swarm"
	"github.com/gorilla/websocket"

	"swarmdash/internal/pki"
)

// TestDialAgentWS_AfterHTTPRequestOverTLS guards against the agent HTTP
// transport and the websocket dialer sharing one *tls.Config: net/http adds
// "h2" to the config it is given, after which the agent negotiates HTTP/2
// on websocket dials too and every console/logs/stats stream fails.
func TestDialAgentWS_AfterHTTPRequestOverTLS(t *testing.T) {
	const secret = "test-secret"

	agentMux := http.NewServeMux()
	agentMux.HandleFunc("/v1/info", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	agentMux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		if conn, err := up.Upgrade(w, r, nil); err == nil {
			conn.Close()
		}
	})
	serverTLS, err := pki.DerivedAgentServerConfig(secret)
	if err != nil {
		t.Fatal(err)
	}
	agent := httptest.NewUnstartedServer(agentMux)
	agent.TLS = serverTLS
	agent.EnableHTTP2 = true // as the real agent's ListenAndServeTLS does
	agent.StartTLS()
	defer agent.Close()

	u, err := url.Parse(agent.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	node := swarm.Node{ID: "n1", Status: swarm.NodeStatus{Addr: host}}
	s := newTestServer(t, newFakeDocker(t, g5FilesDockerMux(g5RunningTask(), node)))
	s.cfg.AgentPort = port
	s.cfg.ClusterSecret = secret
	if s.agentTLS, err = pki.DerivedAdminClientConfig(secret); err != nil {
		t.Fatal(err)
	}

	resp, err := s.agentGet(context.Background(), "n1", "/v1/info")
	if err != nil {
		t.Fatalf("agentGet: %v", err)
	}
	resp.Body.Close()

	conn, err := s.dialAgentWS(context.Background(), "n1", "/ws")
	if err != nil {
		t.Fatalf("dialAgentWS after an HTTP request: %v", err)
	}
	conn.Close()
}
