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
	in := labLogin(t)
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

// labLogin are the arguments of connect for the lab.
func labLogin(t *testing.T) connectIn {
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
	return connectIn{AuthURL: at.AuthURL, CredentialID: at.CredentialID, Region: at.Region,
		CredentialSecret: sdk.Secret(read("credential.secret")), CACert: read("ca.crt"), Interface: "public", Timeout: time.Minute}
}

// labFleet are the settings of the fleet source for the lab.
func labFleet(t *testing.T) fleetIn {
	t.Helper()
	in := labLogin(t)
	return fleetIn{AuthURL: in.AuthURL, CredentialID: in.CredentialID, Region: in.Region, CredentialSecret: in.CredentialSecret, CACert: in.CACert, Interface: in.Interface, Timeout: in.Timeout}
}

// Every kind can be listed, and what the list has is found by its ID.
func TestLabRead(t *testing.T) {
	t.Parallel()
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
func twice[In, Out any](t *testing.T, s *session, f func(sdk.Ctx, *session, In, bool) (sdk.Plan[Out], error), in In) Out {
	t.Helper()
	var p sdk.Plan[Out]
	for i, step := range []struct{ write, changed bool }{{false, true}, {true, true}, {true, false}} {
		var err error
		if p, err = f(labCtx(t), s, in, step.write); err != nil {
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
	t.Parallel()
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
	nothingLeft(t, s, "network", "subnet", "router", "security_group", "port", "floating_ip")
}

// labCtx is the context of a call that gives up after some minutes.
func labCtx(t *testing.T) sdk.Ctx {
	t.Helper()
	c, stop := context.WithTimeout(t.Context(), 8*time.Minute)
	t.Cleanup(stop)
	return sdk.Ctx{Context: c}
}

// sweep runs clean now, for what a run that was cut short has left, and at the
// end of the test.
func sweep(t *testing.T, clean func(ctx sdk.Ctx) []error) {
	t.Helper()
	run := func(ctx context.Context) {
		c, stop := context.WithTimeout(ctx, 3*time.Minute)
		defer stop()
		for _, err := range clean(sdk.Ctx{Context: c}) {
			if err != nil {
				t.Error(err)
			}
		}
	}
	run(t.Context())
	t.Cleanup(func() { run(context.WithoutCancel(t.Context())) })
}

// nothingLeft fails for every object of the kinds that has the mark of the
// session.
func nothingLeft(t *testing.T, s *session, of ...string) {
	t.Helper()
	for _, k := range of {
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

const cirros = "cirros-0.6.3-x86_64-disk"

// A server of Ubuntu tells its host keys, and goes through every state.
func TestLabServer(t *testing.T) {
	t.Parallel()
	const name, disk = labOwner + "-server", labOwner + "-data"
	s := lab(t, owner(name))
	sweep(t, func(ctx sdk.Ctx) []error {
		return []error{
			errOf(server(ctx, s, serverIn{Name: name, State: "absent"}, true)),
			errOf(volume(ctx, s, volumeIn{Name: disk, State: "absent"}, true)),
			errOf(volume(ctx, s, volumeIn{Name: disk + "-2", State: "absent"}, true)),
			errOf(serverGroup(ctx, s, serverGroupIn{Name: name, State: "absent"}, true)),
			errOf(port(ctx, s, portIn{Name: name, State: "absent"}, true)),
			errOf(securityGroup(ctx, s, securityGroupIn{Name: name, State: "absent"}, true)),
			errOf(network(ctx, s, networkIn{Name: name, State: "absent"}, true)),
			errOf(keyPair(ctx, s, keyPairIn{Name: name, State: "absent", PublicKey: labKey}, true)),
		}
	})

	twice(t, s, network, networkIn{Name: name})
	twice(t, s, subnet, subnetIn{Name: name, Network: name, CIDR: "10.77.8.0/24"})
	twice(t, s, securityGroup, securityGroupIn{Name: name})
	twice(t, s, port, portIn{Name: name, Network: name, Addresses: []string{"10.77.8.50"}, SecurityGroups: []string{name}})
	twice(t, s, keyPair, keyPairIn{Name: name, PublicKey: labKey})
	twice(t, s, serverGroup, serverGroupIn{Name: name, Policy: "soft-anti-affinity"})
	twice(t, s, volume, volumeIn{Name: disk, Size: 1})
	twice(t, s, volume, volumeIn{Name: disk + "-2", Size: 1})

	// everything that a creation can say; then what can change
	out := twice(t, s, server, serverIn{Name: name, State: "running", Image: "ubuntu-24.04", Flavor: "ds1G", Networks: []string{name}, Ports: []string{name}, SecurityGroups: []string{name}, KeyPair: name,
		Volumes: []string{disk}, UserData: "#cloud-config\npackage_update: false\n", Metadata: map[string]string{"role": "web"}, ServerGroup: name, Wait: "ssh_keys"})
	if !strings.Contains(out.HostKeys, "ssh-ed25519 AAAA") || !strings.HasPrefix(out.Address, "10.77.8.") || len(out.Addresses[name]) != 2 {
		t.Errorf("%+v", out)
	}
	if text, err := console(ctx(t), s, consoleIn{Server: name, Lines: 5}); err != nil || text.Text == "" {
		t.Errorf("%+v, %v", text, err)
	}
	twice(t, s, volume, volumeIn{Name: disk, Size: 2}) // in use
	twice(t, s, server, serverIn{Name: name, State: "running", SecurityGroups: []string{name, "default"}, Metadata: map[string]string{"role": "db", "sidera_user": "ubuntu"}, Volumes: []string{disk + "-2"}})
	twice(t, s, server, serverIn{Name: name, State: "stopped", Volumes: []string{}})
	twice(t, s, server, serverIn{Name: name, State: "running", Image: "ubuntu-24.04", Flavor: "ds1G"})
	failsWith(t, errOf(server(ctx(t), s, serverIn{Name: name, State: "running", Image: cirros}, true)), "precondition", "ubuntu-24.04")
	failsWith(t, errOf(serverGroup(ctx(t), s, serverGroupIn{Name: name, State: "absent"}, true)), "precondition", "1 servers")
	in := labFleet(t)
	in.Owner, in.Select, in.Address, in.Network = name, map[string]string{"role": "db"}, "fixed", name
	if f, err := fleet(t.Context(), in); err != nil || len(f.Hosts) != 1 || f.Hosts[0].HostKeys != out.HostKeys || f.Hosts[0].User != "ubuntu" || !strings.HasPrefix(f.Hosts[0].Address, "10.77.8.") || f.Hosts[0].Vars["openstack_flavor"] != "ds1G" {
		t.Errorf("%+v, %v", f, err)
	}
	other := lab(t, owner("somebody-else"))
	failsWith(t, errOf(server(ctx(t), other, serverIn{Name: name, State: "absent"}, true)), "precondition", "somebody-else")

	twice(t, s, server, serverIn{Name: name, State: "absent"})
	twice(t, s, serverGroup, serverGroupIn{Name: name, State: "absent"})
	twice(t, s, volume, volumeIn{Name: disk, State: "absent"})
	twice(t, s, volume, volumeIn{Name: disk + "-2", State: "absent"})
	nothingLeft(t, s, "server", "volume")
}

// A server goes from every state to every other, and keeps its address.
func TestLabPower(t *testing.T) {
	t.Parallel()
	const name = labOwner + "-power"
	s := lab(t, owner(name))
	sweep(t, func(ctx sdk.Ctx) []error {
		return []error{
			errOf(server(ctx, s, serverIn{Name: name, State: "absent"}, true)),
			errOf(network(ctx, s, networkIn{Name: name, State: "absent"}, true)),
		}
	})
	twice(t, s, network, networkIn{Name: name})
	twice(t, s, subnet, subnetIn{Name: name, Network: name, CIDR: "10.77.9.0/24"})
	in := serverIn{Name: name, State: "paused", Image: cirros, Flavor: "cirros256", Networks: []string{name}}
	first := twice(t, s, server, in)
	for _, st := range []string{"shelved", "running", "shelved", "stopped", "shelved", "off", "running", "paused", "off", "running", "paused", "running"} {
		in.State = st
		if out := twice(t, s, server, in); out.Address != first.Address || out.ID != first.ID {
			t.Errorf("%s: %+v, was %+v", st, out, first)
		}
	}
	in.State = "stopped"
	twice(t, s, server, in)
	in.State = "paused"
	failsWith(t, errOf(server(ctx(t), s, in, true)), "precondition", "SHUTOFF")
	twice(t, s, server, serverIn{Name: name, State: "absent"})
	nothingLeft(t, s, "server")
}

// Volumes, and a server that starts from one.
func TestLabVolume(t *testing.T) {
	t.Parallel()
	const name = labOwner + "-volume"
	s := lab(t, owner(name))
	sweep(t, func(ctx sdk.Ctx) []error {
		return []error{
			errOf(server(ctx, s, serverIn{Name: name, State: "absent"}, true)),
			errOf(server(ctx, s, serverIn{Name: name + "-none", State: "absent"}, true)),
			errOf(volume(ctx, s, volumeIn{Name: name, State: "absent"}, true)),
			errOf(network(ctx, s, networkIn{Name: name, State: "absent"}, true)),
		}
	})
	var types struct {
		Types []object `json:"volume_types"`
	}
	if err := s.get(t.Context(), "volume", "types", &types); err != nil || len(types.Types) == 0 {
		t.Fatalf("%v, %v", types, err)
	}
	of := types.Types[0].text("name")

	twice(t, s, volume, volumeIn{Name: name, Size: 1, Type: of, Image: cirros, Description: new("the lab of the plugin")})
	twice(t, s, volume, volumeIn{Name: name, Size: 2, Type: of, Image: cirros, Description: new("")})
	failsWith(t, errOf(volume(ctx(t), s, volumeIn{Name: name, Size: 1}, true)), "precondition", "cannot shrink")
	twice(t, s, volume, volumeIn{Name: name, State: "absent"})

	twice(t, s, network, networkIn{Name: name})
	twice(t, s, subnet, subnetIn{Name: name, Network: name, CIDR: "10.77.9.0/24"})
	twice(t, s, server, serverIn{Name: name, State: "stopped", Image: cirros, Flavor: "cirros256", Networks: []string{name}, RootVolume: &rootVolumeIn{Size: 1, Type: of}, Volumes: []string{}, Wait: "active"})
	failsWith(t, errOf(server(ctx(t), s, serverIn{Name: name + "-none", State: "running", Image: cirros, Flavor: "cirros256", Zone: "no-such-zone", Networks: []string{name}}, true)), "openstack", "availability zone")
	twice(t, s, server, serverIn{Name: name, State: "absent"})
	nothingLeft(t, s, "server", "volume")
}

// An object of a kind that the plugin has no operation for: an address scope
// of Neutron.
func TestLabObject(t *testing.T) {
	t.Parallel()
	s := lab(t) // without an owner: an address scope has no tags
	in := genericIn{Service: "network", Path: "address-scopes", Name: labOwner + "-scope", Key: "address_scope", Update: "PUT", State: "absent"}
	sweep(t, func(ctx sdk.Ctx) []error { return []error{errOf(generic(ctx, s, in, true))} })
	made := in
	made.State, made.Create = "present", `{"ip_version": 4}`
	twice(t, s, generic, made)
	twice(t, s, generic, in)
}
