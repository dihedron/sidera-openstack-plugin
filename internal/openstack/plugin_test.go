package openstack

import (
	"context"
	"strings"
	"testing"

	"github.com/dihedron/sidera-openstack-plugin/pkg/metadata"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

func TestPlugin(t *testing.T) {
	was := [3]string{metadata.VersionMajor, metadata.VersionMinor, metadata.VersionPatch}
	t.Cleanup(func() { metadata.VersionMajor, metadata.VersionMinor, metadata.VersionPatch = was[0], was[1], was[2] })
	metadata.VersionMajor, metadata.VersionMinor, metadata.VersionPatch = "1", "2", "3"
	if p := Plugin(); p.Name != "openstack" || p.Version != "1.2.3" || p.Doc == "" {
		t.Errorf("%+v", p)
	}
}

// The marks that sidera shows, which say what a course may do; and every
// operation says when it fails and gives an example.
func TestMarks(t *testing.T) {
	conn, stop, err := sdk.InProcess(Plugin(), pluginv1.UnimplementedExecutorServer{}, pluginv1.UnimplementedEventsServer{})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	m, err := pluginv1.NewProviderClient(conn).GetManifest(context.Background(), &pluginv1.GetManifestRequest{})
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string]bool{"info": true, "list": true, "query": true, "console": true}
	for _, o := range m.GetOperations() {
		if o.GetKind() == pluginv1.OperationKind_OPERATION_KIND_CONNECT {
			continue
		}
		want := pluginv1.Effect_EFFECT_ENSURES
		if reads[o.GetName()] {
			want = pluginv1.Effect_EFFECT_READS
		}
		if o.GetEffect() != want {
			t.Errorf("%s: %s, want %s", o.GetName(), o.GetEffect(), want)
		}
		if d := o.GetDoc(); !strings.Contains(d, "\n\nFails:\n  ") || !strings.Contains(d, "\n\nExample:\n  ") {
			t.Errorf("%s: the documentation has no Fails or no Example", o.GetName())
		}
	}
}
