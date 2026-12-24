package main

import (
	"strings"
	"testing"

	"golang.org/x/mod/module"
)

func TestCheckGraph(t *testing.T) {
	target := installTarget{Version: module.Version{Path: core, Version: "v0.2.0"}, coreFloor: "v0.2.0"}
	main := `{"Path":"example.com/opengo-installcheck"}`
	selected := `{"Path":"github.com/ulims/opengo","Version":"v0.2.0"}`
	cases := []struct {
		name, graph, wantErr string
	}{
		{name: "exact core", graph: main + selected},
		{name: "local replacement", graph: main + `{"Path":"github.com/ulims/opengo","Version":"v0.2.0","Replace":{"Path":"../.."}}`, wantErr: "uses a replacement"},
		{name: "wrong version", graph: main + strings.ReplaceAll(selected, "v0.2.0", "v0.1.0"), wantErr: "resolved"},
		{name: "unexpected core dependency", graph: main + selected + `{"Path":"example.com/dependency","Version":"v1.0.0"}`, wantErr: "dependencies beyond"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkGraph(tc.graph, target)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("checkGraph() = %v, want %q", err, tc.wantErr)
			}
		})
	}
}
