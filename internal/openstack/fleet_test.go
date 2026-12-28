package openstack

import (
	"encoding/json"
	"flag"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// golden compares v, as JSON, with a file of testdata.
func golden(t *testing.T, name string, v any) {
	t.Helper()
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	file := "testdata/" + name + ".json"
	if *update {
		if err := os.WriteFile(file, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file) //nolint:gosec // a file of testdata
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("%s differs: run go test ./internal/openstack -update, and look at the change\n%s", file, got)
	}
}

// machine is a server with addresses on two networks.
func machine(id, name string, meta map[string]any, more ...map[string]any) map[string]any {
	at := func(addr, typ string) map[string]any { return map[string]any{"addr": addr, "OS-EXT-IPS:type": typ} }
	o := obj(id, name, map[string]any{"status": "ACTIVE", "metadata": meta, "flavor": map[string]any{"id": "1"}, "OS-EXT-AZ:availability_zone": "nova",
		"addresses": map[string]any{
			"db":  []any{at("2001:db8::"+id, "fixed"), at("10.1.0."+id, "fixed")},
			"web": []any{at("10.2.0."+id, "fixed"), at("203.0.113."+id, "floating")},
		}})
	for _, m := range more {
		maps.Copy(o, m)
	}
	return o
}

// hosts is a cloud whose servers show each thing that metadata can say.
func hosts(t *testing.T) (*fake, fleetIn) {
	t.Helper()
	f := newFake(t)
	keys := hostKeys(consoleText)
	f.add("compute/flavors", map[string]any{"id": "1", "name": "small"})
	f.add("compute/servers",
		machine("3", "web-2", map[string]any{"role": "web", "sidera_owner": "lab"}, map[string]any{"addresses": map[string]any{}, "status": "BUILD"}),
		machine("2", "web-1", map[string]any{"role": "web", "sidera_owner": "lab", "sidera_key": "k", "sidera_user": "debian", "sidera_port": "2222", "sidera_groups": "web, db,,web",
			"sidera_var_tier": "front", "sidera_host_key_ed25519": keys["ed25519"], "sidera_host_key_ecdsa": keys["ecdsa"]}),
		machine("4", "db-1", map[string]any{"role": "db"}, map[string]any{"flavor": map[string]any{"id": "gone"}}),
		machine("5", "web-1", map[string]any{"role": "web"}, map[string]any{"project_id": theirs, "tenant_id": theirs}), // an administrator sees it
	)
	f.add("compute/servers", machine("7", "db-1", nil, map[string]any{"status": "SOFT_DELETED"}))
	in := f.login()
	return f, fleetIn{AuthURL: in.AuthURL, CredentialID: in.CredentialID, CredentialSecret: in.CredentialSecret, Interface: in.Interface, Timeout: in.Timeout,
		Address: "floating", Login: "root", Become: "sudo"}
}

func TestFleet(t *testing.T) {
	for name, change := range map[string]func(*fleetIn){
		"all":      func(*fleetIn) {},
		"selected": func(in *fleetIn) { in.Select, in.Address, in.Network = map[string]string{"role": "web"}, "fixed", "db" },
		"owned":    func(in *fleetIn) { in.Owner, in.Address = "lab", "fixed" },
		"none":     func(in *fleetIn) { in.Select = map[string]string{"role": "web", "x": ""} },
	} {
		t.Run(name, func(t *testing.T) {
			f, in := hosts(t)
			change(&in)
			got, err := fleet(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			golden(t, "fleet-"+name, got)
			if len(f.revoked) != 1 {
				t.Errorf("revoked %v", f.revoked)
			}
			for _, call := range f.asked {
				if !strings.HasPrefix(call, "GET ") {
					t.Errorf("sent %s", call)
				}
			}
		})
	}
}

func TestFleetRefused(t *testing.T) {
	for name, c := range map[string]struct {
		change    func(*fake, *fleetIn)
		kind, say string
	}{
		"two of one name": {func(f *fake, _ *fleetIn) { f.add("compute/servers", machine("6", "db-1", nil)) }, "ambiguous", "IDs are 4 and 6"},
		"a port":          {meta("sidera_port", "0"), "invalid_argument", `server web-1 (ID 2): metadata sidera_port "0"`},
		"an empty port":   {meta("sidera_port", ""), "invalid_argument", "want a port"},
		"a variable":      {meta("sidera_var_a-b", "x"), "invalid_argument", "identifier"},
		"ours":            {meta("sidera_var_openstack_id", "x"), "invalid_argument", "the plugin's"},
		"no address":      {func(_ *fake, in *fleetIn) { in.AuthURL = "" }, "invalid_argument", "auth_url"},
		"wrong secret":    {func(_ *fake, in *fleetIn) { in.CredentialSecret = sdk.Secret("x") }, "forbidden", ""},
		"no flavors":      {func(f *fake, _ *fleetIn) { f.replies["GET /compute/v2.1/flavors/detail"] = []reply{{status: 403}} }, "forbidden", "flavors"},
	} {
		t.Run(name, func(t *testing.T) {
			f, in := hosts(t)
			c.change(f, &in)
			_, err := fleet(t.Context(), in)
			failsWith(t, err, c.kind, c.say)
		})
	}
}

// meta gives the server web-1 a key of metadata.
func meta(key, value string) func(*fake, *fleetIn) {
	return func(f *fake, _ *fleetIn) {
		f.look("compute/servers", "web-1")["metadata"].(map[string]any)[key] = value
	}
}

// The settings of the source that are arguments of connect have its names,
// types and defaults, but for the user of the cloud: in a fleet, user is that
// of the hosts.
func TestFleetEndpoint(t *testing.T) {
	settings, args := reflect.TypeFor[fleetIn](), reflect.TypeFor[connectIn]()
	for i := range args.NumField() {
		want := args.Field(i)
		have, ok := settings.FieldByName(want.Name)
		tag := want.Tag.Get("sidera")
		if tag == "user" || tag == "password" {
			tag = "os_" + tag
		}
		if !ok || have.Type != want.Type || have.Tag.Get("sidera") != tag {
			t.Errorf("%s: have %q, want %q", want.Name, have.Tag.Get("sidera"), tag)
		}
	}
	// and endpoint passes each on
	in := fleetIn{}
	v := reflect.ValueOf(&in).Elem()
	for i := range args.NumField() {
		switch f := v.FieldByName(args.Field(i).Name); f.Kind() {
		case reflect.String:
			f.SetString("x")
		case reflect.Int64:
			f.SetInt(1)
		default:
			f.Set(reflect.ValueOf(sdk.Secret("x")).Convert(f.Type()))
		}
	}
	out := reflect.ValueOf(in.endpoint())
	for i := range out.NumField() {
		if out.Field(i).IsZero() {
			t.Errorf("endpoint loses %s", args.Field(i).Name)
		}
	}
}

// Whatever the metadata of a server says, the host is right or refused.
func FuzzHost(f *testing.F) {
	f.Add("22", "web,db", "tier", "front", "10.0.0.1")
	f.Add("-1", ",", "openstack_id", "", "x")
	f.Fuzz(func(t *testing.T, port, groups, name, value, addr string) {
		o := object{"id": "1", "name": "a", "metadata": map[string]any{metaPort: port, metaGroups: groups, metaVar + name: value},
			"addresses": map[string]any{"n": []any{map[string]any{"addr": addr, "OS-EXT-IPS:type": "fixed"}}}}
		h, err := fleetIn{Address: "fixed"}.host(o, nil)
		if err != nil {
			return
		}
		if h.Port < 1 || h.Port > 65535 || h.Vars[name] != value || len(h.Vars) != 4 || (h.Address == "") != (h.Unreachable != "") {
			t.Errorf("%+v", h)
		}
		for i, g := range h.Groups {
			if strings.TrimSpace(g) == "" || strings.Contains(g, ",") || slices.Contains(h.Groups[:i], g) {
				t.Errorf("groups %q", h.Groups)
			}
		}
	})
}
