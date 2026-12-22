package agent

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/client"
	"github.com/gorilla/websocket"
)

// TestStreams_AnswerPingsAndStopOnDisconnect covers the send-only logs and
// stats websockets: they must answer admin's keepalive pings while the
// container is quiet, and drop the Docker stream once the peer is gone.
func TestStreams_AnswerPingsAndStopOnDisconnect(t *testing.T) {
	for _, stream := range []string{"logs", "stats"} {
		t.Run(stream, func(t *testing.T) {
			stopped := make(chan struct{})
			docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/containers/c1/"+stream) {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				<-r.Context().Done() // a stream with nothing to say
				close(stopped)
			}))
			defer docker.Close()
			cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(docker.URL, "http://")), client.WithVersion("1.51"))
			if err != nil {
				t.Fatal(err)
			}
			defer cli.Close()

			agent := httptest.NewServer(New(Config{ClusterSecret: "s"}, cli).Handler())
			defer agent.Close()
			conn, _, err := websocket.DefaultDialer.Dial(
				"ws"+strings.TrimPrefix(agent.URL, "http")+"/v1/containers/c1/"+stream,
				http.Header{"Authorization": {"Bearer s"}})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			pong := make(chan struct{}, 1)
			conn.SetPongHandler(func(string) error { pong <- struct{}{}; return nil })
			go func() { _, _, _ = conn.ReadMessage() }()
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-pong:
			case <-time.After(3 * time.Second):
				t.Error("no pong from the agent")
			}

			conn.Close()
			select {
			case <-stopped:
			case <-time.After(3 * time.Second):
				t.Error("docker stream still open after disconnect")
				docker.CloseClientConnections()
			}
		})
	}
}
