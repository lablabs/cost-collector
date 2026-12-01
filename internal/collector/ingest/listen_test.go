package ingest

import "testing"

func TestParseListenSpec(t *testing.T) {
	tests := []struct {
		in      string
		network string
		address string
		auth    AuthMode
		wantErr bool
	}{
		{"tcp://:9090", "tcp", ":9090", AuthToken, false},
		{"tcp://0.0.0.0:9090?auth=none", "tcp", "0.0.0.0:9090", AuthNone, false},
		{"unix:///run/cost/grpc.sock", "unix", "/run/cost/grpc.sock", AuthNone, false},
		{"unix:///run/cost/grpc.sock?auth=token", "unix", "/run/cost/grpc.sock", AuthToken, false},
		{"unix://relative.sock", "", "", "", true},
		{"tcp://:notaport", "", "", "", true},
		{"tcp://:0", "", "", "", true},
		{"tcp://:70000", "", "", "", true},
		{"http://:9090", "", "", "", true},
		{"tcp://:9090?auth=maybe", "", "", "", true},
		{"tcp://:+90", "", "", "", true},
		{"tcp://:9090?auth=none&auth=token", "", "", "", true},
		{"unix:///a.sock#x", "", "", "", true},
		{"tcp://:9090#x", "", "", "", true},
		{"unix:///run//a.sock", "unix", "/run/a.sock", AuthNone, false},
		{"unix:///run/../run/a.sock", "unix", "/run/a.sock", AuthNone, false},
		{"unix:/run/a.sock", "", "", "", true},
		{"unix:///", "", "", "", true},
		{"tcp:9090", "", "", "", true},
		{"tcp://:9090?foo=bar", "", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseListenSpec(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ParseListenSpec(%q) = %+v, want error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseListenSpec(%q) error = %v", tt.in, err)
			}
			if got.Raw != tt.in || got.Network != tt.network || got.Address != tt.address || got.Auth != tt.auth {
				t.Fatalf("ParseListenSpec(%q) = %+v", tt.in, got)
			}
		})
	}
}
