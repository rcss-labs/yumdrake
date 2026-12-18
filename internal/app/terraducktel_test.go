package app

import (
	"context"
	"testing"

	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
)

func TestTerraDuckTelProbeReportsTheVersionAndTheVisibleWorkspaces(t *testing.T) {
	const key = "tdt_probekey123456"
	srv := tdtfake.New(t, key)
	srv.SetVersion("1.4.2")
	srv.AddWorkspace(tdt.Workspace{ID: "w1", Name: "one"})
	srv.AddWorkspace(tdt.Workspace{ID: "w2", Name: "two"})

	version, workspaces, err := TerraDuckTelProbe(context.Background(), srv.URL, key)
	if err != nil || version != "1.4.2" || workspaces != 2 {
		t.Fatalf("probe = %q, %d, %v; want 1.4.2, 2, nil", version, workspaces, err)
	}
	if _, _, err := TerraDuckTelProbe(context.Background(), srv.URL, "tdt_wrongkey123456"); err == nil {
		t.Fatal("probe with a wrong key succeeded")
	}
}
