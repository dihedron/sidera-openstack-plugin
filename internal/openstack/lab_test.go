//go:build lab

package openstack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// lab is a session on the cloud that LAB describes: the directory
// secrets/devstack that the module devstack of the library writes.
func lab(t *testing.T, change ...func(*connectIn)) *session {
	t.Helper()
	dir := os.Getenv("LAB")
	if dir == "" {
		t.Fatal("LAB is not set: want the directory secrets/devstack of the lab")
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(filepath.Clean(dir), name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var at struct {
		AuthURL      string `json:"auth_url"`
		CredentialID string `json:"credential_id"`
		Region       string `json:"region"`
	}
	if err := json.Unmarshal(read("connection.json"), &at); err != nil {
		t.Fatal(err)
	}
	in := connectIn{AuthURL: at.AuthURL, CredentialID: at.CredentialID, Region: at.Region,
		CredentialSecret: sdk.Secret(read("credential.secret")), CACert: read("ca.crt"), Interface: "public", Timeout: time.Minute}
	for _, c := range change {
		c(&in)
	}
	s, err := connect(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := disconnect(context.WithoutCancel(t.Context()), s); err != nil {
			t.Error(err)
		}
	})
	return s
}

// Every kind can be listed, and what the list has is found by its ID.
func TestLabRead(t *testing.T) {
	s := lab(t)
	for name, k := range kinds {
		out, err := list(ctx(t), s, listIn{Kind: name, Limit: 1000})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		t.Logf("%s: %d", name, out.Count)
		var all []object
		if err := json.Unmarshal([]byte(out.JSON), &all); err != nil {
			t.Fatal(err)
		}
		for _, o := range all[:min(3, len(all))] {
			if got, err := info(ctx(t), s, infoIn{Kind: name, Name: k.idOf(o)}); err != nil || got.ID != k.idOf(o) {
				t.Errorf("%s %s: %+v, %v", name, k.idOf(o), got, err)
			}
		}
	}
	for service, path := range map[string]string{"compute": "limits", "network": "extensions", "volume": "limits", "image": "schemas/image"} {
		if out, err := query(ctx(t), s, queryIn{Service: service, Path: path}); err != nil || !out.Exists {
			t.Errorf("%s: %+v, %v", service, out, err)
		}
	}
}

// labOwner marks what the lab makes: the tests touch nothing else.
const labOwner = "sidera-plugin-lab"

// labName is a name that nobody else uses, and labKey a public key made for
// the lab, whose private half is thrown away.
const (
	labName = "sidera-plugin-lab"
	labKey  = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGl0bmV2ZXJvcGVuc2FueXRoaW5nYXRhbGxhdGFsbCEh lab"
)

// twice makes a call three times: a simulation, which predicts a change, a run
// that makes it, and another that changes nothing.
func twice[In any](t *testing.T, s *session, f func(sdk.Ctx, *session, In, bool) (sdk.Plan[objectOut], error), in In) objectOut {
	t.Helper()
	var p sdk.Plan[objectOut]
	for i, step := range []struct{ write, changed bool }{{false, true}, {true, true}, {true, false}} {
		var err error
		if p, err = f(ctx(t), s, in, step.write); err != nil {
			t.Fatalf("%+v, step %d: %v", in, i, err)
		}
		if p.Changed != step.changed {
			t.Errorf("%+v, step %d: changed is %v\n%s", in, i, p.Changed, p.Diff)
		}
		if i == 1 {
			t.Logf("%s", p.Diff)
		}
	}
	return p.Out
}

// The objects of Neutron and the key pair go through every state, and leave
// nothing behind.
func TestLabNetwork(t *testing.T) {
	s := lab(t, owner(labOwner))
	const name, second = labName, labName + "-2"
	port1 := []ruleIn{{Direction: "ingress", Protocol: "tcp", Ports: "22", Remote: "0.0.0.0/0"}, {Direction: "ingress", Protocol: "any", Remote: name}, {Direction: "ingress", Protocol: "icmp", Remote: "::/0"}}
	clean := func(ctx sdk.Ctx) {
		for _, err := range []error{
			errOf(floatingIP(ctx, s, floatingIPIn{Name: name, State: "absent"}, true)),
			errOf(port(ctx, s, portIn{Name: name, State: "absent"}, true)),
			errOf(router(ctx, s, routerIn{Name: name, State: "absent"}, true)),
			errOf(securityGroup(ctx, s, securityGroupIn{Name: name, State: "absent"}, true)),
			errOf(network(ctx, s, networkIn{Name: name, State: "absent"}, true)),
			errOf(keyPair(ctx, s, keyPairIn{Name: name, State: "absent", PublicKey: labKey}, true)),
		} {
			if err != nil {
				t.Error(err)
			}
		}
	}
	clean(ctx(t)) // what a run that was cut short has left
	t.Cleanup(func() { clean(sdk.Ctx{Context: context.WithoutCancel(t.Context())}) })

	twice(t, s, network, networkIn{Name: name, Description: new("the lab of the plugin")})
	twice(t, s, network, networkIn{Name: name, Description: new(""), MTU: new(1300)})
	twice(t, s, subnet, subnetIn{Name: name, Network: name, CIDR: "10.77.0.0/24", DNS: []string{"192.0.2.53", "192.0.2.54"}, Pools: []string{"10.77.0.100-10.77.0.199"}, Routes: map[string]string{"10.79.0.0/16": "10.77.0.9"}})
	twice(t, s, subnet, subnetIn{Name: name, DNS: []string{"192.0.2.54", "192.0.2.53"}, Routes: map[string]string{}, Pools: []string{"10.77.0.50-10.77.0.60", "10.77.0.100-10.77.0.199"}})
	twice(t, s, subnet, subnetIn{Name: second, Network: name, CIDR: "10.78.0.0/24", DHCP: new(false)})
	twice(t, s, router, routerIn{Name: name, ExternalNetwork: new("public"), Subnets: []string{name}, Routes: map[string]string{"10.79.0.0/16": "10.77.0.9"}})
	twice(t, s, router, routerIn{Name: name, Subnets: []string{second}, Routes: map[string]string{"10.79.0.0/16": "10.78.0.9"}})
	twice(t, s, router, routerIn{Name: name, Subnets: []string{name, second}, Routes: map[string]string{}})
	twice(t, s, securityGroup, securityGroupIn{Name: name, Rules: port1})
	twice(t, s, securityGroup, securityGroupIn{Name: name, Rules: append(port1[1:], ruleIn{Direction: "egress", Protocol: "udp", Ports: "53"}, ruleIn{Direction: "egress", Protocol: "tcp", Ports: "8000-8999", Remote: "192.0.2.7"})})
	twice(t, s, port, portIn{Name: name, Network: name, Addresses: []string{"10.77.0.50"}, SecurityGroups: []string{name}, AllowedAddresses: []string{"10.77.0.60", "10.77.1.0/24"}})
	twice(t, s, port, portIn{Name: name, SecurityGroups: []string{}, AllowedAddresses: []string{}, Addresses: []string{"10.77.0.51"}})
	if out := twice(t, s, floatingIP, floatingIPIn{Name: name, Network: "public"}); !address(out.Address) {
		t.Errorf("%+v", out)
	}
	twice(t, s, floatingIP, floatingIPIn{Name: name, Port: new(name)})
	twice(t, s, floatingIP, floatingIPIn{Name: name, Port: new("")})
	twice(t, s, keyPair, keyPairIn{Name: name, PublicKey: labKey})

	other := lab(t, owner("somebody-else"))
	failsWith(t, errOf(network(ctx(t), other, networkIn{Name: name, State: "absent"}, true)), "precondition", "somebody-else")
	failsWith(t, errOf(network(ctx(t), s, networkIn{Name: name, State: "absent"}, true)), "precondition", "in use")

	twice(t, s, floatingIP, floatingIPIn{Name: name, State: "absent"})
	twice(t, s, port, portIn{Name: name, State: "absent"})
	twice(t, s, router, routerIn{Name: name, State: "absent"})
	twice(t, s, securityGroup, securityGroupIn{Name: name, State: "absent"})
	twice(t, s, subnet, subnetIn{Name: second, State: "absent"})
	twice(t, s, network, networkIn{Name: name, State: "absent"})
	twice(t, s, keyPair, keyPairIn{Name: name, State: "absent", PublicKey: labKey})
	for _, k := range []string{"network", "subnet", "router", "security_group", "port", "floating_ip"} {
		all, err := s.all(t.Context(), kinds[k], nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range all {
			if s.owns("", o) == nil || strings.HasPrefix(o.text("description"), halfMade) {
				t.Errorf("left: %s %v", k, o)
			}
		}
	}
}
