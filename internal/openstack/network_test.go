package openstack

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// call1 is the key of a call.
var call1 = strings.Repeat("0a", 16)

func owner(name string) func(*connectIn) { return func(in *connectIn) { in.Owner = name } }

// Every operation passes sidera's harness: the simulation predicts a change
// and makes none, the first run makes it, and the second changes nothing.
func TestObjectsIdempotent(t *testing.T) {
	f := newFake(t)
	f.add("network/networks", obj(f.next(), "public", map[string]any{"project_id": theirs, "router:external": true}))
	f.add("compute/servers", obj(f.next(), "web-1"))
	f.add("network/ports", obj(f.next(), "", map[string]any{"device_id": f.look("compute/servers", "web-1")["id"], "fixed_ips": []any{}}))
	t.Setenv("OS_SECRET", "right")
	os := fmt.Sprintf(`openstack.connect(auth_url = %q, credential_id = "cred", credential_secret = secret("env:OS_SECRET"), owner = "lab")`, f.URL+"/identity/v3")
	for _, call := range []string{
		`openstack.network(%s, name = "web", description = "for the web", mtu = 1400, port_security = True, external = False, shared = False)`,
		`openstack.network(%s, name = "web", description = "", mtu = 1300)`,
		`openstack.subnet(%s, name = "web", network = "web", cidr = "10.0.0.0/24", dns = ["192.0.2.53", "192.0.2.54"], pools = ["10.0.0.100-10.0.0.199"], routes = {"10.9.0.0/16": "10.0.0.9"})`,
		`openstack.subnet(%s, name = "web", network = "web", cidr = "10.0.0.0/24", dns = ["192.0.2.54", "192.0.2.53"], gateway = "", dhcp = False)`,
		`openstack.subnet(%s, name = "web", dns = [], routes = {})`,
		`openstack.subnet(%s, name = "db", network = "web", cidr = "2001:db8::/64")`,
		`openstack.router(%s, name = "out", external_network = "public", subnets = ["web"], routes = {"10.9.0.0/16": "10.0.0.9"})`,
		`openstack.router(%s, name = "out", external_network = "", subnets = ["db"], routes = {})`,
		`openstack.router(%s, name = "out", external_network = "public", subnets = ["web", "db"], routes = {"10.8.0.0/16": "10.0.0.9"})`,
		`openstack.security_group(%s, name = "web", rules = [{"protocol": "tcp", "ports": "443", "remote": "0.0.0.0/0"}, {"protocol": "any", "remote": "web"}])`,
		`openstack.security_group(%s, name = "web", rules = [{"protocol": "tcp", "ports": "443", "remote": "0.0.0.0/0"}, {"protocol": "icmp", "remote": "::/0"}, {"protocol": "udp", "ports": "53", "direction": "egress"}])`,
		`openstack.security_group(%s, name = "web", description = "x")`,
		`openstack.security_group(%s, name = "web", rules = [])`,
		`openstack.port(%s, name = "vip", network = "web", addresses = ["10.0.0.50"], security_groups = ["web"], allowed_addresses = ["10.0.0.60", "10.0.0.61"])`,
		`openstack.port(%s, name = "vip", addresses = ["10.0.0.51", "10.0.0.50"], security_groups = [], allowed_addresses = [])`,
		`openstack.floating_ip(%s, name = "www", network = "public")`,
		`openstack.floating_ip(%s, name = "www", network = "public", port = "vip")`,
		`openstack.floating_ip(%s, name = "www", port = "")`,
		`openstack.floating_ip(%s, name = "www", server = "web-1")`,
		`openstack.key_pair(%s, name = "ops", public_key = "ssh-ed25519 AAAAC3Nza me@here")`,
		`openstack.key_pair(%s, name = "ops", public_key = "ssh-ed25519 AAAAC3Nza", state = "absent")`,
		`openstack.floating_ip(%s, name = "www", state = "absent")`,
		`openstack.port(%s, name = "vip", state = "absent")`,
		`openstack.router(%s, name = "out", state = "absent")`,
		`openstack.security_group(%s, name = "web", state = "absent")`,
		`openstack.subnet(%s, name = "db", state = "absent")`,
		`openstack.subnet(%s, name = "web", state = "absent")`,
		`openstack.network(%s, name = "web", state = "absent")`,
	} {
		sdktest.Idempotent(t, Plugin(), sdktest.Shell{}, fmt.Sprintf(call, os))
	}
	for at, objects := range f.objects {
		if want := map[string]int{"network/networks": 1, "compute/servers": 1, "network/ports": 1}[at]; len(objects) != want {
			t.Errorf("%s: %d left, want %d: %v", at, len(objects), want, objects)
		}
	}
}

// What the harness does not see: the values that arrive, the tag, and the
// description that replaces the key of the call.
func TestWhatIsMade(t *testing.T) {
	f := newFake(t)
	s := f.session(t, owner("lab"))
	if _, err := network(ctx(t), s, networkIn{Name: "web"}, true); err != nil {
		t.Fatal(err)
	}
	n := f.look("network/networks", "web")
	if n["description"] != "" || fmt.Sprint(n["tags"]) != "[sidera:lab]" {
		t.Errorf("%v", n)
	}
	p, err := subnet(ctx(t), s, subnetIn{Name: "web", Network: "web", CIDR: "2001:db8::/64"}, true)
	if err != nil || f.look("network/subnets", "web")["ip_version"] != 6.0 || f.look("network/subnets", "web")["network_id"] != n["id"] || p.Out.ID == "" {
		t.Errorf("%+v, %v, %v", p, err, f.objects["network/subnets"])
	}
	if p, err = floatingIP(ctx(t), s, floatingIPIn{Name: "www", Network: "web"}, true); err != nil || p.Out.Address != "203.0.113.9" {
		t.Errorf("%+v, %v", p, err)
	}
	if p, err = port(ctx(t), s, portIn{Name: "p", Network: "web"}, true); err != nil || p.Out.Address != "10.0.0.77" {
		t.Errorf("%+v, %v", p, err)
	}
	// without an owner there is no tag, and nothing is refused
	s = f.session(t)
	if _, err := network(ctx(t), s, networkIn{Name: "db"}, true); err != nil || fmt.Sprint(f.look("network/networks", "db")["tags"]) != "[]" {
		t.Errorf("%v, %v", err, f.look("network/networks", "db"))
	}
	if _, err := network(ctx(t), s, networkIn{Name: "web", MTU: new(9000)}, true); err != nil {
		t.Error(err)
	}
}

// A simulation of a course that builds from nothing works: what an earlier
// call would make stands for its ID.
func TestSimulateFromNothing(t *testing.T) {
	f := newFake(t)
	s := f.session(t, owner("lab"))
	for name, try := range map[string]func() (sdk.Plan[objectOut], error){
		"network: web (not made yet)": func() (sdk.Plan[objectOut], error) {
			return subnet(ctx(t), s, subnetIn{Name: "a", Network: "web", CIDR: "10.0.0.0/24"}, false)
		},
		"subnet: web (not made yet)": func() (sdk.Plan[objectOut], error) {
			return router(ctx(t), s, routerIn{Name: "a", Subnets: []string{"web"}, Routes: map[string]string{"10.9.0.0/16": "10.0.0.9"}}, false)
		},
		"rule: ingress IPv6 any group itself": func() (sdk.Plan[objectOut], error) {
			return securityGroup(ctx(t), s, securityGroupIn{Name: "a", Rules: []ruleIn{{Direction: "ingress", Protocol: "any", Remote: "a"}}}, false)
		},
		"port: that of the server web (not made yet)": func() (sdk.Plan[objectOut], error) {
			return floatingIP(ctx(t), s, floatingIPIn{Name: "a", Network: "public", Server: "web"}, false)
		},
		"public_key: ssh-ed25519 AAAAx": func() (sdk.Plan[objectOut], error) {
			return keyPair(ctx(t), s, keyPairIn{Name: "a", PublicKey: "ssh-ed25519 AAAAx"}, false)
		},
	} {
		p, err := try()
		if err != nil || !p.Changed || !strings.Contains(strings.ReplaceAll(p.Diff, "server: ", "port: "), "+ "+name) {
			t.Errorf("%s: %+v, %v", name, p, err)
		}
	}
	for _, call := range f.asked {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("a simulation sent %s", call)
		}
	}
}

// Calls that are refused, before anything is changed.
func TestRefused(t *testing.T) {
	f := newFake(t)
	f.add("network/networks", obj("n1", "web", map[string]any{"tags": []any{"other"}}), obj("n2", "own", map[string]any{"tags": []any{"sidera:lab"}}))
	f.add("network/subnets", obj("s1", "a", map[string]any{"network_id": "n1", "cidr": "10.0.0.0/24", "ip_version": 4}))
	f.add("compute/servers", obj("v1", "web"))
	f.add("compute/os-keypairs", map[string]any{"name": "ops", "public_key": "ssh-ed25519 AAAAother x"})
	s := f.session(t, owner("lab"))
	for name, c := range map[string]struct {
		err       error
		kind, say string
	}{
		"change without the mark": {errOf(network(ctx(t), s, networkIn{Name: "web", MTU: new(9)}, true)), "precondition", "sidera:lab"},
		"delete without the mark": {errOf(network(ctx(t), s, networkIn{Name: "web", State: "absent"}, true)), "precondition", "sidera:lab"},
		"and in a simulation":     {errOf(network(ctx(t), s, networkIn{Name: "web", State: "absent"}, false)), "precondition", "sidera:lab"},
		"an ID that is not there": {errOf(network(ctx(t), s, networkIn{Name: id1}, true)), "not_found", "give a name"},
		"another range":           {errOf(subnet(ctx(t), s, subnetIn{Name: "a", Network: "web", CIDR: "10.1.0.0/24"}, true)), "precondition", "cidr is 10.0.0.0/24, not 10.1.0.0/24"},
		"another network":         {errOf(subnet(ctx(t), s, subnetIn{Name: "a", Network: "own", CIDR: "10.0.0.0/24"}, true)), "precondition", "network is n1, not n2"},
		"no range":                {errOf(subnet(ctx(t), s, subnetIn{Name: "b", Network: "web"}, true)), "invalid_argument", "network and cidr"},
		"a bad range":             {errOf(subnet(ctx(t), s, subnetIn{Name: "b", Network: "web", CIDR: "10.0.0.5/24"}, true)), "invalid_argument", "cidr"},
		"a bad pool":              {errOf(subnet(ctx(t), s, subnetIn{Name: "a", Pools: []string{"10.0.0.1"}}, true)), "invalid_argument", "pools"},
		"no such network":         {errOf(subnet(ctx(t), s, subnetIn{Name: "b", Network: "x", CIDR: "10.0.0.0/24"}, true)), "not_found", "no network x"},
		"no such subnet":          {errOf(router(ctx(t), s, routerIn{Name: "r", Subnets: []string{"x"}}, true)), "not_found", "no subnet x"},
		"no such way out":         {errOf(router(ctx(t), s, routerIn{Name: "r", ExternalNetwork: new("x")}, true)), "not_found", "no network x"},
		"a port without network":  {errOf(port(ctx(t), s, portIn{Name: "p"}, true)), "invalid_argument", "network"},
		"a port on no network":    {errOf(port(ctx(t), s, portIn{Name: "p", Network: "x"}, true)), "not_found", "no network x"},
		"a bad address":           {errOf(port(ctx(t), s, portIn{Name: "p", Network: "web", Addresses: []string{"x"}}, true)), "invalid_argument", "addresses"},
		"no such group":           {errOf(port(ctx(t), s, portIn{Name: "p", Network: "web", SecurityGroups: []string{"x"}}, true)), "not_found", "no security group x"},
		"both ends":               {errOf(floatingIP(ctx(t), s, floatingIPIn{Name: "w", Port: new("p"), Server: "web"}, true)), "invalid_argument", "one of them"},
		"no pool of addresses":    {errOf(floatingIP(ctx(t), s, floatingIPIn{Name: "w"}, true)), "invalid_argument", "network"},
		"no such pool":            {errOf(floatingIP(ctx(t), s, floatingIPIn{Name: "w", Network: "x"}, true)), "not_found", "no network x"},
		"no such port":            {errOf(floatingIP(ctx(t), s, floatingIPIn{Name: "w", Network: "web", Port: new("p")}, true)), "not_found", "no port p"},
		"no such server":          {errOf(floatingIP(ctx(t), s, floatingIPIn{Name: "w", Network: "web", Server: "x"}, true)), "not_found", "no server x"},
		"a server without a port": {errOf(floatingIP(ctx(t), s, floatingIPIn{Name: "w", Network: "web", Server: "web"}, true)), "precondition", "0 ports"},
		"a bad rule":              {errOf(securityGroup(ctx(t), s, securityGroupIn{Name: "g", Rules: []ruleIn{{Protocol: "tcp"}}}, true)), "invalid_argument", "remote is needed"},
		"another key":             {errOf(keyPair(ctx(t), s, keyPairIn{Name: "ops", PublicKey: "ssh-ed25519 AAAAx"}, true)), "precondition", "another public key"},
		"another key, absent":     {errOf(keyPair(ctx(t), s, keyPairIn{Name: "ops", PublicKey: "ssh-ed25519 AAAAx", State: "absent"}, true)), "precondition", "another public key"},
		"no key":                  {errOf(keyPair(ctx(t), s, keyPairIn{Name: "x", PublicKey: "-----BEGIN"}, true)), "invalid_argument", "public_key"},
	} {
		t.Run(name, func(t *testing.T) { failsWith(t, c.err, c.kind, c.say) })
	}
	for _, call := range f.asked {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("sent %s", call)
		}
	}
}

func errOf(_ sdk.Plan[objectOut], err error) error { return err }

// A creation whose answer is lost is not sent again: the plugin finds what it
// made by the key of the call.
func TestCreationAnswerLost(t *testing.T) {
	const post = "POST /network/v2.0/networks"
	made := func(f *fake) (n int) {
		for _, c := range f.asked {
			if c == post {
				n++
			}
		}
		return n
	}
	f := newFake(t)
	f.replies[post] = []reply{{status: 502, after: true}}
	w := want{kind: "network", name: "web", present: true, description: new("d")}
	p, err := f.session(t, owner("lab")).ensure(t.Context(), call1, w, true)
	if err != nil || !p.Changed || made(f) != 1 || len(f.objects["network/networks"]) != 1 {
		t.Fatalf("%+v, %v, %v", p, err, f.asked)
	}
	if n := f.look("network/networks", "web"); n["description"] != "d" || fmt.Sprint(n["tags"]) != "[sidera:lab]" {
		t.Errorf("%v", n)
	}

	// an answer that nobody can read is as good as none
	f = newFake(t)
	f.replies[post] = []reply{{status: 201, body: "{}", after: true}}
	if _, err := f.session(t).ensure(t.Context(), call1, w, true); err != nil || made(f) != 1 {
		t.Errorf("%v, %v", err, f.asked)
	}

	// nothing was made: the error of the cloud, and no second attempt
	f = newFake(t)
	f.replies[post] = []reply{{status: 502}}
	_, err = f.session(t).ensure(t.Context(), call1, w, true)
	failsWith(t, err, "openstack", "502", "create network web")
	f.replies[post] = []reply{{status: 409, body: `{"NeutronError": {"type": "OverQuota", "message": "Quota"}}`}}
	_, err = f.session(t).ensure(t.Context(), call1, w, true)
	failsWith(t, err, "quota")
	if made(f) != 2 {
		t.Errorf("%v", f.asked)
	}
}

// A run that is cut short between the requests of a creation leaves an object
// that the same call finishes, and that no other call takes for its own.
func TestCreationCutShort(t *testing.T) {
	for _, cut := range []string{"/tags/sidera:lab", ""} { // at the tag, or at the description
		for _, w := range []want{
			{kind: "network", name: "web", present: true, description: new("d"), fields: []field{{arg: "mtu", name: "mtu", value: 1400}}},
			{kind: "floating_ip", name: "www", present: true},
		} {
			f := newFake(t)
			k := kinds[w.kind]
			at := "PUT /network/v2.0/" + k.path + "/" + fmt.Sprintf("%032x", 1) + cut
			f.replies[at] = []reply{{status: 500}}
			s := f.session(t, owner("lab"))
			_, err := s.ensure(t.Context(), call1, w, true)
			failsWith(t, err, "openstack", "finish")

			if w.kind == "network" { // a floating IP that is half made has no name yet
				_, err = s.ensure(t.Context(), id1[1:]+"0", w, true)
				failsWith(t, err, "precondition", "half made", fmt.Sprintf("%032x", 1))
			}
			p, err := s.ensure(t.Context(), call1, w, false)
			if err != nil || !p.Changed {
				t.Errorf("simulation: %+v, %v", p, err)
			}
			w.fields = slices.Clone(w.fields)
			if len(w.fields) > 0 { // the course may ask for something else by now
				w.fields[0].value = 1300
			}
			p, err = s.ensure(t.Context(), call1, w, true)
			if err != nil || !p.Changed || len(f.objects["network/"+k.path]) != 1 {
				t.Fatalf("%+v, %v, %v", p, err, f.objects)
			}
			o := f.objects["network/"+k.path][0]
			if !slices.Contains(o["tags"].([]any), any("sidera:lab")) || strings.HasPrefix(o["description"].(string), halfMade) || w.kind == "network" && o["mtu"] != 1300.0 {
				t.Errorf("%v", o)
			}
			if p, err := s.ensure(t.Context(), id1[1:]+"1", w, true); err != nil || p.Changed {
				t.Errorf("later: %+v, %v", p, err)
			}
		}
	}
}

// Two runs, or a run and a person, that change an object at the same time.
func TestChangedMeanwhile(t *testing.T) {
	f := newFake(t)
	f.add("network/networks", obj(id1, "web", map[string]any{"revision_number": 4.0}))
	s := f.session(t)
	f.replies["PUT /network/v2.0/networks/"+id1] = []reply{{status: 412, body: `{"NeutronError": {"type": "RevisionNumberConstraintFailed", "message": "Constrained to 4"}}`}}
	_, err := network(ctx(t), s, networkIn{Name: "web", MTU: new(9)}, true)
	failsWith(t, err, "concurrent_modification", "change network web")
	// gone already, when the course wants it gone
	f.replies["DELETE /network/v2.0/networks/"+id1] = []reply{{status: 404}}
	if p, err := network(ctx(t), s, networkIn{Name: "web", State: "absent"}, true); err != nil || !p.Changed {
		t.Errorf("%+v, %v", p, err)
	}
	// in use
	f.add("network/ports", obj("p", "x", map[string]any{"network_id": id1}))
	_, err = network(ctx(t), s, networkIn{Name: "web", State: "absent"}, true)
	failsWith(t, err, "precondition", "still in use", "delete network web")
}

// The parts of a change that fail are errors, and name what was being done.
func TestPartsFail(t *testing.T) {
	const router1, group1 = "/network/v2.0/routers/r1", "/network/v2.0/security-groups/g1"
	rules := []any{map[string]any{"id": "old", "direction": "ingress", "ethertype": "IPv4", "protocol": "tcp", "remote_ip_prefix": "0.0.0.0/0"}}
	routed := func(s *session, ctx sdk.Ctx) error {
		return errOf(router(ctx, s, routerIn{Name: "r", Subnets: []string{"a"}, Routes: map[string]string{"10.9.0.0/16": "10.0.0.9"}}, true))
	}
	gone := func(s *session, ctx sdk.Ctx) error {
		return errOf(router(ctx, s, routerIn{Name: "r", State: "absent"}, true))
	}
	guarded := func(s *session, ctx sdk.Ctx) error {
		return errOf(securityGroup(ctx, s, securityGroupIn{Name: "g", Rules: []ruleIn{{Direction: "ingress", Protocol: "udp", Remote: "0.0.0.0/0"}}}, true))
	}
	for call, c := range map[string]struct {
		try func(*session, sdk.Ctx) error
		say string
	}{
		"PUT " + router1 + "/add_router_interface":    {routed, "change router r"},
		"PUT " + router1 + "/remove_router_interface": {routed, "change router r"},
		"PUT " + router1:                                {routed, "change router r"},
		"GET " + "/network/v2.0/ports":                  {routed, "router r"},
		"GET " + "/network/v2.0/ports ":                 {gone, "delete router r"},
		"PUT " + router1 + " ":                          {gone, "delete router r"},
		"POST /network/v2.0/security-group-rules":       {guarded, "add the rule ingress IPv4 udp 0.0.0.0/0"},
		"DELETE /network/v2.0/security-group-rules/old": {guarded, "remove the rule ingress IPv4 tcp 0.0.0.0/0"},
	} {
		f := newFake(t)
		f.add("network/routers", obj("r1", "r", map[string]any{"routes": []any{map[string]any{"destination": "10.7.0.0/16", "nexthop": "10.0.0.7"}}}))
		f.add("network/subnets", obj("a1", "a"))
		f.add("network/ports", obj("p1", "", map[string]any{"device_id": "r1", "device_owner": "network:router_interface", "fixed_ips": []any{map[string]any{"subnet_id": "old"}}}),
			obj("p2", "", map[string]any{"device_id": "r1", "device_owner": "network:router_gateway", "fixed_ips": []any{map[string]any{"subnet_id": "public"}}}))
		f.add("network/security-groups", obj("g1", "g", map[string]any{"security_group_rules": slices.Clone(rules)}))
		f.replies[strings.TrimSpace(call)] = []reply{{status: 400, body: `{"NeutronError": {"type": "X", "message": "no"}}`}}
		failsWith(t, c.try(f.session(t), ctx(t)), "openstack", c.say, "400: no")
	}
}

// A key pair whose creation got no answer is found by its name.
func TestKeyPairAnswerLost(t *testing.T) {
	const post = "POST /compute/v2.1/os-keypairs"
	in := keyPairIn{Name: "ops", PublicKey: "ssh-ed25519 AAAAx me"}
	f := newFake(t)
	f.replies[post] = []reply{{status: 502, after: true}}
	if p, err := keyPair(ctx(t), f.session(t), in, true); err != nil || p.Out.ID != "ops" {
		t.Errorf("%+v, %v", p, err)
	}
	f = newFake(t)
	f.replies[post] = []reply{{status: 502}, {status: 200}}
	_, err := keyPair(ctx(t), f.session(t), in, true)
	failsWith(t, err, "openstack", "create key pair ops", "502")
	_, err = keyPair(ctx(t), f.session(t), in, true)
	failsWith(t, err, "concurrent_modification")
	f.add("compute/os-keypairs", map[string]any{"name": "ops", "public_key": in.PublicKey})
	f.replies["DELETE /compute/v2.1/os-keypairs/ops"] = []reply{{status: http.StatusForbidden}}
	in.State = "absent"
	_, err = keyPair(ctx(t), f.session(t), in, true)
	failsWith(t, err, "forbidden", "delete key pair ops")
}

func TestSame(t *testing.T) {
	list := func(v ...any) []any { return v }
	for i, c := range []struct {
		want, have any
		ordered    bool
		same       bool
	}{
		{list("a", "b"), list("b", "a"), false, true},
		{list("a", "b"), list("b", "a"), true, false},
		{list("a", "a"), list("a", "b"), false, false},
		{list("a"), list("a", "b"), false, false},
		{list(), nil, false, false},
		{map[string]any{"a": "1"}, map[string]any{"a": "1", "b": "2"}, false, true},
		{map[string]any{"a": "1"}, nil, false, false},
		{nil, nil, false, true},
		{nil, "x", false, false},
	} {
		if got := same(c.want, c.have, c.ordered); got != c.same {
			t.Errorf("%d: same(%v, %v, %v) = %v", i, c.want, c.have, c.ordered, got)
		}
	}
}

// The rules of a course in every spelling.
func TestRules(t *testing.T) {
	for _, c := range []struct {
		in   ruleIn
		want string // or the error
	}{
		{ruleIn{"ingress", "tcp", "22", "192.0.2.7/24"}, "ingress IPv4 tcp 22 192.0.2.0/24"},
		{ruleIn{"ingress", "6", "1-65535", "192.0.2.7"}, "ingress IPv4 tcp 192.0.2.7/32"},
		{ruleIn{"ingress", "TCP", "80-80", "::/0"}, "ingress IPv6 tcp 80 ::/0"},
		{ruleIn{"ingress", "icmp", "", "2001:db8::1"}, "ingress IPv6 icmp 2001:db8::1/128"},
		{ruleIn{"ingress", "vrrp", "", "lb"}, "ingress IPv4 vrrp group id-lb, ingress IPv6 vrrp group id-lb"},
		{ruleIn{"egress", "any", "", ""}, "egress IPv4 any 0.0.0.0/0, egress IPv6 any ::/0"},
		{ruleIn{"ingress", "200", "", "0.0.0.0/0"}, "ingress IPv4 200 0.0.0.0/0"},
		{ruleIn{"ingress", "", "", "0.0.0.0/0"}, "protocol is empty"},
		{ruleIn{"ingress", "300", "", "0.0.0.0/0"}, "no protocol"},
		{ruleIn{"ingress", "a b", "", "0.0.0.0/0"}, "no protocol"},
		{ruleIn{"ingress", "icmp", "8", "0.0.0.0/0"}, "no ports"},
		{ruleIn{"ingress", "any", "80", "0.0.0.0/0"}, "no ports"},
		{ruleIn{"ingress", "tcp", "0", "0.0.0.0/0"}, "want a port"},
		{ruleIn{"ingress", "tcp", "9-8", "0.0.0.0/0"}, "want a port"},
		{ruleIn{"ingress", "tcp", "65536", "0.0.0.0/0"}, "want a port"},
		{ruleIn{"ingress", "tcp", "ssh", "0.0.0.0/0"}, "want a port"},
		{ruleIn{"ingress", "tcp", "", ""}, "remote is needed"},
		{ruleIn{"ingress", "tcp", "", "10.0.0.0/33"}, "want a range"},
	} {
		rs, err := c.in.parse(func(name string) (string, error) { return "id-" + name, nil })
		var got []string
		for _, r := range rs {
			got = append(got, r.String())
		}
		if err != nil {
			failsWith(t, err, "invalid_argument", c.want)
		} else if s := strings.Join(got, ", "); s != c.want {
			t.Errorf("%+v: %s, want %s", c.in, s, c.want)
		}
	}
}

// The rules of Neutron that a course cannot write are equal to none.
func TestRuleOf(t *testing.T) {
	base := map[string]any{"direction": "ingress", "ethertype": "IPv4", "protocol": "icmp"}
	for want, more := range map[string]map[string]any{
		"ingress IPv4 icmp 0.0.0.0/0":               {},
		"ingress IPv4 icmp type 8 code 0 0.0.0.0/0": {"port_range_min": "8", "port_range_max": "0"},
		"ingress IPv4 icmp addresses a1":            {"remote_address_group_id": "a1"},
		"ingress IPv4 icmp odd":                     {"remote_ip_prefix": "odd"},
	} {
		o := object(maps.Clone(base))
		maps.Copy(o, more)
		if got := ruleOf(o).String(); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// What a rule becomes on its way to Neutron and back is the same rule: else
// every run would remove it and make it again.
func FuzzRule(f *testing.F) {
	f.Add("tcp", "22", "192.0.2.7/24", false)
	f.Add("58", "", "web", true)
	f.Add("udp", "1-65535", "::ffff:1.2.3.4/96", false)
	f.Fuzz(func(t *testing.T, protocol, ports, remote string, egress bool) {
		in := ruleIn{Direction: "ingress", Protocol: protocol, Ports: ports, Remote: remote}
		if egress {
			in.Direction = "egress"
		}
		rs, err := in.parse(func(string) (string, error) { return "id", nil })
		if err != nil {
			return
		}
		for _, r := range rs {
			back, err := plain(r.body("g"))
			if err != nil {
				t.Fatal(err)
			}
			if got := ruleOf(back.(map[string]any)); got != r {
				t.Errorf("%+v became %+v", r, got)
			}
		}
	})
}
