// Package openstack is the plugin: the namespace openstack and its
// operations, which .specs/sidera-openstack-plugin.md in sidera's repository
// describes.
package openstack

import (
	_ "embed" // the documentation of the operations
	"strings"

	"github.com/dihedron/sidera-openstack-plugin/pkg/metadata"
	"github.com/dihedron/sidera/pkg/sdk"
)

// Plugin is what sidera loads. Its name and version are the ones that
// "sidera plugin install openstack@VERSION FILE" checks: MAJOR.MINOR.PATCH,
// so without the suffix of a snapshot build.
func Plugin() *sdk.Plugin {
	return &sdk.Plugin{
		Name:    "openstack",
		Version: metadata.VersionMajor + "." + metadata.VersionMinor + "." + metadata.VersionPatch,
		Sidera:  "[0.19.0,)",
		Doc:     "Manages what a project has in an OpenStack cloud: networks, security groups, volumes, key pairs and servers.",
		Namespaces: []sdk.Namespace{{
			Name: "openstack",
			Connect: sdk.Endpoint[*session, connectIn]{
				Doc:        "A project of an OpenStack cloud, in one region",
				Connect:    connect,
				Disconnect: disconnect,
			},
			Operations: []sdk.Operation{
				reader("info", info),
				reader("list", list),
				reader("query", query),
			},
		}},
	}
}

//go:embed docs/openstack.md
var docs string

// doc is the documentation of an operation: what follows its heading,
// "# openstack.NAME", in docs/openstack.md. It is in the format that sidera
// reads (.specs/sidera-language-server.md of sidera, §2).
func doc(name string) string {
	_, after, ok := strings.Cut("\n"+docs, "\n# openstack."+name+"\n")
	if !ok {
		panic("no documentation of openstack." + name) // a constant name: caught by the first test
	}
	d, _, _ := strings.Cut(after, "\n# ")
	return strings.TrimSpace(d)
}

// reader is an operation that only looks: it never counts as a change.
func reader[In, Out any](name string, f func(sdk.Ctx, *session, In) (Out, error)) sdk.Operation {
	return sdk.APIOp[*session, In, Out]{Name: name, Doc: doc(name), Effect: sdk.Reads, Check: func(ctx sdk.Ctx, s *session, in In) (sdk.Plan[Out], error) {
		out, err := f(ctx, s, in)
		return sdk.Plan[Out]{Out: out}, err
	}}
}
