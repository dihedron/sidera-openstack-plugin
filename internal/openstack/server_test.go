package openstack

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
	"golang.org/x/crypto/ssh"
)

// consoleText is what a server prints at its first start, its host keys
// included; the private halves were never kept.
//
//go:embed testdata/console.log
var consoleText string

// site is a cloud with what a server needs.
func site(t *testing.T) *fake {
	t.Helper()
	f := newFake(t)
	f.console = consoleText
	f.add("image/images", obj("i1", "debian", map[string]any{"owner": theirs}), obj("i2", "alpine"))
	f.add("compute/flavors", map[string]any{"id": "1", "name": "small"}, map[string]any{"id": "2", "name": "large"})
	f.add("network/networks", obj("n1", "web"), obj("n2", "db"))
	f.add("network/security-groups", obj("g1", "web"), obj("g2", "ssh"))
	f.add("network/ports", obj("p1", "vip", map[string]any{"device_id": "", "network_id": "n2", "security_groups": []any{"own"}}))
	return f
}

// quick is a session that does not pause between two looks.
func (f *fake) quick(t *testing.T, change ...func(*connectIn)) *session {
	t.Helper()
	s := f.session(t, change...)
	s.poll = time.Millisecond
	return s
}

func web(change ...func(*serverIn)) serverIn {
	in := serverIn{Name: "web-1", State: "running", Image: "debian", Flavor: "small", Networks: []string{"web"}, Wait: "active"}
	for _, c := range change {
		c(&in)
	}
	return in
}

// A server, its volumes and its group go through every state, twice each.
func TestServersIdempotent(t *testing.T) {
	f := site(t)
	t.Setenv("OS_SECRET", "right")
	os := fmt.Sprintf(`openstack.connect(auth_url = %q, credential_id = "cred", credential_secret = secret("env:OS_SECRET"), owner = "lab")`, f.URL+"/identity/v3")
	for _, call := range []string{
		`openstack.volume(%s, name = "data", size = 1, description = "d", type = "lvm", zone = "nova")`,
		`openstack.volume(%s, name = "data", size = 2, description = "")`,
		`openstack.volume(%s, name = "disk", size = 1, image = "alpine")`,
		`openstack.server_group(%s, name = "apart", policy = "soft-anti-affinity")`,
		`openstack.server(%s, name = "web-1", image = "debian", flavor = "small", networks = ["web"], ports = ["vip"], security_groups = ["web"], key_pair = "ops",
			volumes = ["data"], user_data = "#cloud-config", metadata = {"role": "web"}, root_volume = {"size": 5, "type": "lvm"}, zone = "nova", server_group = "apart", wait = "ssh_keys")`,
		`openstack.server(%s, name = "web-1", security_groups = ["web", "ssh"])`,
		`openstack.server(%s, name = "web-1", volumes = ["disk"], state = "stopped")`,
		`openstack.server(%s, name = "web-1", metadata = {"sidera_user": "debian"}, state = "stopped")`,
		`openstack.server(%s, name = "web-1", metadata = {}, volumes = [])`,
		`openstack.server(%s, name = "web-1", state = "paused")`,
		`openstack.server(%s, name = "web-1", state = "shelved")`,
		`openstack.server(%s, name = "web-1", state = "off")`,
		`openstack.server(%s, name = "web-1", state = "running", metadata = {"role": "db"})`,
		`openstack.server(%s, name = "web-1", state = "absent")`,
		`openstack.server(%s, name = "off", image = "alpine", flavor = "2", networks = ["db"], state = "stopped")`,
		`openstack.server(%s, name = "off", state = "absent")`,
		`openstack.server_group(%s, name = "apart", state = "absent")`,
		`openstack.volume(%s, name = "disk", state = "absent")`,
		`openstack.volume(%s, name = "data", state = "absent")`,
	} {
		sdktest.Idempotent(t, Plugin(), sdktest.Shell{}, fmt.Sprintf(call, os))
	}
	for at, want := range map[string]int{"compute/servers": 0, "volume/volumes": 0, "compute/os-server-groups": 0, "network/ports": 1} {
		if len(f.objects[at]) != want {
			t.Errorf("%s: want %d, have %v", at, want, f.objects[at])
		}
	}
}

// What a creation asks of Nova, and what the course gets back.
func TestServerCreation(t *testing.T) {
	f := site(t)
	f.slow = 2
	f.add("volume/volumes", obj("v1", "data", map[string]any{"status": "available", "size": 1, "metadata": map[string]any{}}))
	f.add("compute/os-server-groups", map[string]any{"id": "sg", "name": "apart", "policies": []any{"affinity"}, "members": []any{}})
	s := f.quick(t, owner("lab"))
	in := web(func(in *serverIn) {
		in.Ports, in.SecurityGroups, in.KeyPair, in.Volumes = []string{"vip"}, []string{"ssh"}, "ops", []string{"data"}
		in.UserData, in.Metadata, in.ServerGroup, in.Wait = "#cloud-config", map[string]string{"role": "web"}, "apart", "ssh_keys"
	})
	p, err := server(ctx(t), s, in, true)
	if err != nil {
		t.Fatal(err)
	}
	srv := f.look("compute/servers", "web-1")
	got, _ := json.Marshal(map[string]any{"group": srv["group"], "networks": srv["networks"], "groups": srv["security_groups"], "disks": srv["block_device_mapping_v2"], "data": srv["user_data"], "key": srv["key_name"]})
	want := `{"data":"I2Nsb3VkLWNvbmZpZw==","disks":[{"boot_index":0,"delete_on_termination":true,"destination_type":"local","source_type":"image","uuid":"i1"},{"boot_index":-1,"delete_on_termination":false,"destination_type":"volume","source_type":"volume","uuid":"v1"}],"group":"sg","groups":[{"name":"g2"}],"key":"ops","networks":[{"uuid":"n1"},{"port":"p1"}]}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	meta := object(srv).metadata()
	if meta["role"] != "web" || meta[metaOwner] != "lab" || !strings.HasPrefix(meta[metaHostKey+"ed25519"], "ssh-ed25519 AAAA") || !strings.HasPrefix(meta[metaHostKey+"ecdsa"], "ecdsa-sha2-nistp256 AAAA") {
		t.Errorf("%v", meta)
	}
	if p.Out.Address != "10.0.0.7" || p.Out.ID != srv["id"] || len(strings.Split(p.Out.HostKeys, "\n")) != 2 || fmt.Sprint(p.Out.Addresses) != "map[web:[10.0.0.7]]" || strings.Contains(p.Out.JSON, "s3cret") {
		t.Errorf("%+v", p.Out)
	}
	if v := object(f.look("volume/volumes", "data")); len(v.objects("attachments")) != 1 {
		t.Errorf("%v", v)
	}
	if p, err := server(ctx(t), s, in, true); err != nil || p.Changed || p.Out.HostKeys == "" {
		t.Errorf("again: %+v, %v", p, err)
	}

	// from a volume of a type, which needs a newer version of the API
	in = web(func(in *serverIn) {
		in.Name, in.Networks, in.RootVolume = "web-2", nil, &rootVolumeIn{Size: 9, Type: "ssd", Keep: true}
	})
	if _, err := server(ctx(t), s, in, true); err != nil {
		t.Fatal(err)
	}
	srv = f.look("compute/servers", "web-2")
	got, _ = json.Marshal(map[string]any{"image": srv["imageRef"], "networks": srv["networks"], "disks": srv["block_device_mapping_v2"]})
	if want := `{"disks":[{"boot_index":0,"delete_on_termination":false,"destination_type":"volume","source_type":"image","uuid":"i1","volume_size":9,"volume_type":"ssd"}],"image":null,"networks":"auto"}`; string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// the volume that it starts from is not one that the course left out
	if p, err := server(ctx(t), s, serverIn{Name: "web-2", State: "running", Volumes: []string{}}, true); err != nil || p.Changed {
		t.Errorf("%+v, %v", p, err)
	}
}

// The first address of a server.
func TestServerAddress(t *testing.T) {
	at := func(addr, typ string) map[string]any { return map[string]any{"addr": addr, "OS-EXT-IPS:type": typ} }
	for want, nets := range map[string]map[string]any{
		"":            {},
		"2001:db8::1": {"a": []any{at("2001:db8::1", "fixed"), at("2001:db8::2", "fixed")}},
		"10.0.0.1":    {"b": []any{at("10.0.0.2", "fixed")}, "a": []any{at("2001:db8::1", "fixed"), at("10.0.0.1", "fixed")}},
		"203.0.113.1": {"a": []any{at("odd", "fixed"), at("10.0.0.1", "fixed"), at("203.0.113.1", "floating")}},
	} {
		if out, err := serverOf(object{"id": "x", "addresses": nets}); err != nil || out.Address != want {
			t.Errorf("%+v, %v, want %s", out, err, want)
		}
	}
}

// A server that fails to start ends the operation at once, with the reason of
// Nova, and stays there.
func TestServerError(t *testing.T) {
	f := site(t)
	f.slow, f.fault = 2, "No valid host was found."
	s := f.quick(t)
	_, err := server(ctx(t), s, web(), true)
	failsWith(t, err, "openstack", "No valid host was found.", "web-1")
	_, err = server(ctx(t), s, web(), true)
	failsWith(t, err, "openstack", "state ERROR", "No valid host")
	if p, err := server(ctx(t), s, web(func(in *serverIn) { in.State = "absent" }), true); err != nil || !p.Changed || len(f.objects["compute/servers"]) != 0 {
		t.Errorf("%+v, %v", p, err)
	}
	_, err = volume(ctx(t), s, volumeIn{Name: "data", Size: 1}, true)
	failsWith(t, err, "openstack", "state error", "create volume data")
	_, err = volume(ctx(t), s, volumeIn{Name: "data", Size: 1}, true)
	failsWith(t, err, "openstack", "state error")
}

// A server that is deleted is gone, whatever Nova still shows.
func TestServerGone(t *testing.T) {
	f := site(t)
	for i, st := range []string{"DELETED", "SOFT_DELETED"} {
		f.add("compute/servers", obj([]string{id1, "b"}[i], "web-1", map[string]any{"status": st, "metadata": map[string]any{}}))
	}
	s := f.quick(t)
	for _, name := range []string{"web-1", id1} {
		if p, err := server(ctx(t), s, serverIn{Name: name, State: "absent"}, true); err != nil || p.Changed {
			t.Errorf("%s: %+v, %v", name, p, err)
		}
	}
	if p, err := server(ctx(t), s, web(), true); err != nil || !p.Changed {
		t.Errorf("%+v, %v", p, err)
	}
	// the deletion ends when the server shows as deleted
	f.objects["compute/servers"][2]["status"] = "ACTIVE"
	id := f.objects["compute/servers"][2]["id"].(string)
	f.replies["DELETE /compute/v2.1/servers/"+id] = []reply{{status: 204}}
	f.replies["GET /compute/v2.1/servers/"+id] = []reply{{status: 200, body: `{"server": {"id": "x", "status": "DELETED"}}`}}
	if p, err := server(ctx(t), s, serverIn{Name: "web-1", State: "absent"}, true); err != nil || !p.Changed {
		t.Errorf("%+v, %v", p, err)
	}
}

// The wait for a server ends with the operation, and says for what it was.
func TestServerDeadline(t *testing.T) {
	f := site(t)
	f.slow = 1 << 30
	s := f.quick(t)
	c, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	_, err := server(sdk.Ctx{Context: c}, s, web(), true)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "server web-1") {
		t.Errorf("%v", err)
	}
	// a request that was cut short may still be served
	set := func(console string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.slow, f.console = 0, console
	}
	set("no keys here")
	c, stop2 := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop2()
	_, err = server(sdk.Ctx{Context: c}, s, web(func(in *serverIn) { in.Name, in.Wait = "web-2", "ssh_keys" }), true)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "host keys on the console") {
		t.Errorf("%v", err)
	}
	// another call does not read them later: anybody may have printed them
	set(consoleText)
	_, err = server(ctx(t), s, web(func(in *serverIn) { in.Name, in.Wait = "web-2", "ssh_keys" }), true)
	failsWith(t, err, "precondition", "host keys are not known")
}

// A creation whose answer is lost is found by the key of its call.
func TestPostAnswerLost(t *testing.T) {
	const post = "POST /compute/v2.1/servers"
	body := func() map[string]any {
		return map[string]any{"server": map[string]any{"name": "web-1", "flavorRef": "1", "metadata": map[string]string{metaKey: call1}}}
	}
	f := site(t)
	f.replies[post] = []reply{{status: 502, after: true}, {status: 202, body: "{}", after: true}, {status: 502}, {status: 403}}
	s := f.quick(t)
	id, err := s.post(t.Context(), kinds["server"], "web-1", call1, body(), nil)
	if err != nil || id != f.look("compute/servers", "web-1")["id"] {
		t.Errorf("%s, %v", id, err)
	}
	f.objects["compute/servers"] = nil
	if id, err = s.post(t.Context(), kinds["server"], "web-1", call1, body(), nil); err != nil || id == "" {
		t.Errorf("%s, %v", id, err)
	}
	f.objects["compute/servers"] = nil
	_, err = s.post(t.Context(), kinds["server"], "web-1", call1, body(), nil)
	failsWith(t, err, "openstack", "502")
	_, err = s.post(t.Context(), kinds["server"], "web-1", call1, body(), nil)
	failsWith(t, err, "forbidden")

	const group = "POST /compute/v2.1/os-server-groups"
	in := serverGroupIn{Name: "apart", Policy: "affinity"}
	f.replies[group] = []reply{{status: 502}, {status: 200}, {status: 502, after: true}}
	_, err = serverGroup(ctx(t), s, in, true)
	failsWith(t, err, "openstack", "502", "create server group apart")
	_, err = serverGroup(ctx(t), s, in, true)
	failsWith(t, err, "concurrent_modification")
	if p, err := serverGroup(ctx(t), s, in, true); err != nil || p.Out.ID == "" {
		t.Errorf("%+v, %v", p, err)
	}
}

// What is refused, with nothing changed.
func TestServerRefused(t *testing.T) {
	f := site(t)
	mark := func(more map[string]any) map[string]any {
		o := map[string]any{"status": "ACTIVE", "metadata": map[string]any{metaOwner: "lab"}, "image": map[string]any{"id": "i1"}, "flavor": map[string]any{"id": "1"}}
		maps.Copy(o, more)
		return o
	}
	f.add("compute/servers", obj("a", "mine", mark(nil)), obj("b", "other", mark(map[string]any{"metadata": map[string]any{}})), obj("c", "rescued", mark(map[string]any{"status": "RESCUE"})),
		obj("d", "old", mark(map[string]any{"image": map[string]any{"id": "gone"}})))
	f.add("volume/volumes",
		obj("v1", "data", map[string]any{"status": "in-use", "size": 5, "volume_type": "lvm", "availability_zone": "nova", "metadata": map[string]any{metaOwner: "lab"}, "attachments": []any{map[string]any{"server_id": "a", "device": "/dev/vdb"}}}),
		obj("v2", "other", map[string]any{"status": "available", "size": 5, "metadata": map[string]any{}, "volume_image_metadata": map[string]any{"image_id": "i1", "image_name": "debian"}}),
		obj("v3", "odd", map[string]any{"status": "available"}))
	f.add("compute/os-server-groups", map[string]any{"id": "sg", "name": "apart", "policies": []any{"affinity"}, "members": []any{"a"}})
	s := f.quick(t, owner("lab"))
	srv := func(in serverIn) error {
		if in.State == "" {
			in.State = "running"
		}
		_, err := server(ctx(t), s, in, true)
		return err
	}
	for name, c := range map[string]struct {
		err       error
		kind, say string
	}{
		"no image":               {srv(serverIn{Name: "x", Flavor: "small"}), "invalid_argument", "image and flavor"},
		"no such image":          {srv(web(func(in *serverIn) { in.Image = "x" })), "not_found", "no image x"},
		"no such group":          {srv(web(func(in *serverIn) { in.ServerGroup = "x" })), "not_found", "no server group x"},
		"no such volume":         {srv(web(func(in *serverIn) { in.Volumes = []string{"x"} })), "not_found", "no volume x"},
		"an ID":                  {srv(web(func(in *serverIn) { in.Name = id1 })), "not_found", "give a name"},
		"a key of the plugin":    {srv(web(func(in *serverIn) { in.Metadata = map[string]string{metaOwner: "me"} })), "invalid_argument", metaOwner},
		"long metadata":          {srv(web(func(in *serverIn) { in.Metadata = map[string]string{"k": strings.Repeat("x", 256)} })), "invalid_argument", "255"},
		"long user data":         {srv(web(func(in *serverIn) { in.UserData = strings.Repeat("x", maxUserData) })), "invalid_argument", "48 KiB"},
		"no disk":                {srv(web(func(in *serverIn) { in.RootVolume = &rootVolumeIn{} })), "invalid_argument", "root_volume"},
		"another image":          {srv(serverIn{Name: "mine", Image: "alpine"}), "precondition", "image is debian, not alpine"},
		"another flavor":         {srv(serverIn{Name: "mine", Flavor: "large"}), "precondition", "flavor is small, not large"},
		"another network":        {srv(serverIn{Name: "mine", Networks: []string{"web"}}), "precondition", "networks"},
		"another port":           {srv(serverIn{Name: "mine", Ports: []string{"vip"}}), "precondition", "ports"},
		"without the mark":       {srv(serverIn{Name: "other", State: "stopped"}), "precondition", "owner lab"},
		"delete without it":      {srv(serverIn{Name: "other", State: "absent"}), "precondition", "owner lab"},
		"another state":          {srv(serverIn{Name: "rescued"}), "precondition", "RESCUE"},
		"no such volume, later":  {srv(serverIn{Name: "mine", Volumes: []string{"x"}}), "not_found", "no volume x"},
		"no such group, later":   {srv(serverIn{Name: "mine", SecurityGroups: []string{"x"}}), "not_found", "no security group x"},
		"no such network, later": {srv(serverIn{Name: "mine", Networks: []string{"x"}}), "not_found", "no network x"},
		"no such port, later":    {srv(serverIn{Name: "mine", Ports: []string{"x"}}), "not_found", "no port x"},
		"a volume shrinks":       {errOf(volume(ctx(t), s, volumeIn{Name: "data", Size: 4}, true)), "precondition", "cannot shrink"},
		"a volume in use":        {errOf(volume(ctx(t), s, volumeIn{Name: "data", State: "absent"}, true)), "precondition", "in use by the server"},
		"another type":           {errOf(volume(ctx(t), s, volumeIn{Name: "data", Type: "ssd"}, true)), "precondition", "type is lvm, not ssd"},
		"another zone":           {errOf(volume(ctx(t), s, volumeIn{Name: "data", Zone: "b"}, true)), "precondition", "zone is nova, not b"},
		"no image on it":         {errOf(volume(ctx(t), s, volumeIn{Name: "data", Image: "debian"}, true)), "precondition", "image is none"},
		"another image on it":    {errOf(volume(ctx(t), s, volumeIn{Name: "other", Image: "alpine"}, true)), "precondition", "image is debian"},
		"a volume of others":     {errOf(volume(ctx(t), s, volumeIn{Name: "other", Size: 6}, true)), "precondition", "owner lab"},
		"delete it":              {errOf(volume(ctx(t), s, volumeIn{Name: "other", State: "absent"}, true)), "precondition", "owner lab"},
		"no size":                {errOf(volume(ctx(t), s, volumeIn{Name: "new"}, true)), "invalid_argument", "size is needed"},
		"a bad size":             {errOf(volume(ctx(t), s, volumeIn{Name: "new", Size: -1}, true)), "invalid_argument", "size"},
		"no size from the cloud": {errOf(volume(ctx(t), s, volumeIn{Name: "odd", Size: 1}, true)), "openstack", "no size"},
		"the ID of a volume":     {errOf(volume(ctx(t), s, volumeIn{Name: id1, Size: 1}, true)), "not_found", "give a name"},
		"a volume of no image":   {errOf(volume(ctx(t), s, volumeIn{Name: "new", Size: 1, Image: "x"}, true)), "not_found", "no image x"},
		"a group in use":         {errOf(serverGroup(ctx(t), s, serverGroupIn{Name: "apart", State: "absent"}, true)), "precondition", "1 servers"},
		"another policy":         {errOf(serverGroup(ctx(t), s, serverGroupIn{Name: "apart", Policy: "anti-affinity"}, true)), "precondition", "policy"},
		"no policy":              {errOf(serverGroup(ctx(t), s, serverGroupIn{Name: "new"}, true)), "invalid_argument", "policy"},
		"the ID of a group":      {errOf(serverGroup(ctx(t), s, serverGroupIn{Name: id1, Policy: "affinity"}, true)), "not_found", "give a name"},
	} {
		t.Run(name, func(t *testing.T) { failsWith(t, c.err, c.kind, c.say) })
	}
	// a server whose image is gone from the cloud is still right
	if err := srv(serverIn{Name: "old", Image: "debian"}); err != nil {
		t.Error(err)
	}
	for _, call := range f.asked {
		if !strings.HasPrefix(call, "GET ") {
			t.Errorf("sent %s", call)
		}
	}
}

// A volume grows while a server uses it, and a call waits for one that is
// still being made.
func TestVolumeGrows(t *testing.T) {
	f := site(t)
	f.slow = 2
	f.add("volume/volumes", obj("v1", "data", map[string]any{"status": "in-use", "size": 5, "metadata": map[string]any{}, "attachments": []any{map[string]any{"server_id": "a", "device": "/dev/vdb"}}}))
	s := f.quick(t)
	if p, err := volume(ctx(t), s, volumeIn{Name: "data", Size: 6}, true); err != nil || !p.Changed || f.look("volume/volumes", "data")["size"] != 6.0 {
		t.Errorf("%+v, %v", p, err)
	}
	next := obj("v2", "new", map[string]any{"size": 1, "metadata": map[string]any{}})
	f.goTo(next, "creating", "available")
	f.add("volume/volumes", next)
	if p, err := volume(ctx(t), s, volumeIn{Name: "new", Size: 2}, true); err != nil || !p.Changed || next["size"] != 2.0 {
		t.Errorf("%+v, %v", p, err)
	}
	if p, err := volume(ctx(t), s, volumeIn{Name: "new", State: "absent"}, true); err != nil || !p.Changed || f.look("volume/volumes", "new") != nil {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestConsole(t *testing.T) {
	f := site(t)
	f.add("compute/servers", obj("a", "web-1"))
	s := f.session(t)
	out, err := console(ctx(t), s, consoleIn{Server: "web-1", Lines: 1})
	if err != nil || out.Text != "web-1 login: " {
		t.Errorf("%q, %v", out.Text, err)
	}
	_, err = console(ctx(t), s, consoleIn{Server: "x", Lines: 1})
	failsWith(t, err, "not_found", "no server x")
	_, err = console(ctx(t), s, consoleIn{Server: "web-1"})
	failsWith(t, err, "invalid_argument", "lines")
	f.replies["POST /compute/v2.1/servers/a/action"] = []reply{{status: 200, body: "x"}, {status: 409}}
	_, err = console(ctx(t), s, consoleIn{Server: "web-1", Lines: 1})
	failsWith(t, err, "openstack", "console")
	_, err = console(ctx(t), s, consoleIn{Server: "web-1", Lines: 1})
	failsWith(t, err, "precondition")
}

// The host keys of a console: the first complete block, and only keys that
// are whole.
func TestHostKeys(t *testing.T) {
	good := hostKeys(consoleText)
	if len(good) != 2 {
		t.Fatalf("%v", good)
	}
	block := func(lines ...string) string {
		return keysBegin + "\n" + strings.Join(lines, "\n") + "\n" + keysEnd + "\n"
	}
	later := block(strings.Replace(good["ed25519"], "ssh-ed25519", "ssh-rsa", 1))
	for name, c := range map[string]struct {
		log  string
		want []string // the kinds; nil is not there yet
	}{
		"nothing":        {"login:", nil},
		"no end yet":     {keysBegin + "\n" + good["ed25519"], nil},
		"nothing inside": {block("x"), []string{}},
		"with a prefix":  {block("[   12.3] cloud-init[9]: " + good["ed25519"] + " root@x\r"), []string{"ed25519"}},
		"cut in two":     {block(good["ed25519"][:40]+"[ 13.0] eth0: link up", good["ecdsa"]), []string{"ecdsa"}},
		"another type":   {block(strings.Replace(good["ecdsa"], "nistp256", "nistp384", 1)), []string{}},
		"later ones":     {block(good["ecdsa"]) + later + block(good["ed25519"]), []string{"ecdsa"}},
	} {
		got := hostKeys(c.log)
		if (got == nil) != (c.want == nil) || !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(slices.Values(c.want))) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	f := site(t)
	f.console = block("x")
	_, err := server(ctx(t), f.quick(t), web(func(in *serverIn) { in.Wait = "ssh_keys" }), true)
	failsWith(t, err, "openstack", "no host key")
}

// Whatever a console holds, what comes out is a key that SSH can read and that
// fits in the metadata.
func FuzzHostKeys(f *testing.F) {
	f.Add(consoleText)
	f.Add(keysBegin + "\nssh-ed25519 AAAA\n" + keysEnd)
	f.Fuzz(func(t *testing.T, log string) {
		for name, key := range hostKeys(log) {
			if _, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(key)); err != nil || len(rest) > 0 || len(key) > 255 || name != "ed25519" && name != "ecdsa" {
				t.Errorf("%s: %q, %v", name, key, err)
			}
		}
	})
}
