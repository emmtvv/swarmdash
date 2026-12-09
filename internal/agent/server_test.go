package agent

import "testing"

func TestConfigMode(t *testing.T) {
	ca := Config{TLSCertFile: "a.crt", TLSKeyFile: "a.key", TLSCAFile: "ca.crt"}
	tests := []struct {
		name    string
		cfg     Config
		want    string
		wantErr bool
	}{
		{"default is tls", Config{ClusterSecret: "s"}, ModeDerivedTLS, false},
		{"insecure opt-in", Config{ClusterSecret: "s", InsecureHTTP: true}, ModeInsecureHTTP, false},
		{"no secret, no certs", Config{}, "", true},
		{"no secret, insecure", Config{InsecureHTTP: true}, "", true},
		{"ca mode needs no secret", ca, ModeCATLS, false},
		{"ca mode plus insecure", Config{TLSCertFile: "a", TLSKeyFile: "b", TLSCAFile: "c", InsecureHTTP: true}, "", true},
		{"partial ca config", Config{ClusterSecret: "s", TLSCertFile: "a", TLSKeyFile: "b"}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.cfg.Mode()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Mode() err = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("Mode() = %q, want %q", got, tt.want)
			}
		})
	}
}
