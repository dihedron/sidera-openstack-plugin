package openstack

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const id1 = "0123456789abcdef0123456789abcdef"

// Every kind is found by its name and by its ID, or is absent.
func TestInfo(t *testing.T) {
	f := newFake(t)
	for name, k := range kinds {
		o := obj(id1, "web")
		if k.name != "" {
			o = obj(id1, "", map[string]any{k.name: "web", "floating_ip_address": "203.0.113.7"})
		}
		f.add(k.service+"/"+k.path, o)
		f.add(k.service+"/"+k.path, obj("fedcba9876543210fedcba9876543210", "other"))
		s := f.session(t)
		refs := []string{"web", id1}
		switch name {
		case "key_pair":
			refs = refs[:1]
		case "floating_ip":
			refs = append(refs, "203.0.113.7")
		}
		for _, ref := range refs {
			out, err := info(ctx(t), s, infoIn{Kind: name, Name: ref})
			if err != nil || !out.Exists || out.ID != k.idOf(o) || !strings.Contains(out.JSON, id1) {
				t.Errorf("%s %s: %+v, %v", name, ref, out, err)
			}
		}
		for _, ref := range []string{"nothing", "00000000000000000000000000000000"} {
			if out, err := info(ctx(t), s, infoIn{Kind: name, Name: ref}); err != nil || out.Exists || out.JSON != "" {
				t.Errorf("%s %s: %+v, %v", name, ref, out, err)
			}
		}
	}
	_, err := info(ctx(t), f.session(t), infoIn{Kind: "server_group"})
	failsWith(t, err, "invalid_argument", "server group", "empty")
}

// Two objects of one name are an error with their IDs, whatever page they are
// on; an ID wins over a name; those of other projects count only where a
// project uses them.
func TestAmbiguous(t *testing.T) {
	f := newFake(t)
	f.pages = 1
	f.add("network/networks", obj("b", "web"), obj("a", "web"), obj("c", "b"))
	f.add("image/images", obj("i2", "debian"), obj("i1", "debian", map[string]any{"owner": theirs}))
	f.add("compute/flavors", obj("m1", "small"), obj("small", "m1"))
	f.add("network/security-groups", obj("g1", "default"), obj("g2", "default", map[string]any{"project_id": theirs}))
	s := f.session(t)
	_, err := s.find(t.Context(), "network", "web")
	failsWith(t, err, "ambiguous", "network web", "a, b")
	_, err = s.find(t.Context(), "image", "debian")
	failsWith(t, err, "ambiguous", "i1, i2")
	for kind, want := range map[string][2]string{"flavor": {"small", "small"}, "security_group": {"default", "g1"}} {
		if o, err := s.find(t.Context(), kind, want[0]); err != nil || o.text("id") != want[1] {
			t.Errorf("%s: %v, %v", kind, o, err)
		}
	}
}

func TestList(t *testing.T) {
	f := newFake(t)
	f.pages = 2
	for i, name := range []string{"e", "d", "c", "b", "a"} {
		f.add("compute/servers", obj(fmt.Sprint(i), name, map[string]any{"status": map[bool]string{true: "ACTIVE", false: "SHUTOFF"}[i%2 == 0], "locked": i == 0, "size": 12345678901234567, "metadata": map[string]any{"role": "web"}}))
	}
	f.add("network/networks", obj("1", "web"), obj("2", "db"))
	f.add("compute/os-keypairs", map[string]any{"name": "ops", "public_key": "ssh-ed25519 x"})
	s := f.session(t)
	names := func(in listIn) string {
		t.Helper()
		if in.Limit == 0 {
			in.Limit = 1000
		}
		out, err := list(ctx(t), s, in)
		if err != nil {
			t.Fatal(err)
		}
		var all []struct{ Name string }
		if err := json.Unmarshal([]byte(out.JSON), &all); err != nil || len(all) != out.Count || all == nil {
			t.Errorf("%+v: %v", out, err)
		}
		var b strings.Builder
		for _, o := range all {
			b.WriteString(o.Name + " ")
		}
		return strings.TrimSpace(b.String())
	}
	for _, c := range []struct {
		in   listIn
		want string
	}{
		{listIn{Kind: "server"}, "a b c d e"},
		{listIn{Kind: "server", Filter: map[string]string{"status": "ACTIVE"}}, "a c e"},
		{listIn{Kind: "server", Filter: map[string]string{"status": "ACTIVE", "locked": "true"}}, "e"},
		{listIn{Kind: "server", Filter: map[string]string{"size": "12345678901234567", "name": "b"}}, "b"},
		{listIn{Kind: "server", Filter: map[string]string{"metadata": `{"role":"web"}`, "name": "b"}}, "b"},
		{listIn{Kind: "network", Filter: map[string]string{"name": "web"}}, "web"},
		{listIn{Kind: "network", Filter: map[string]string{"name": "none"}}, ""},
		{listIn{Kind: "key_pair"}, "ops"},
		{listIn{Kind: "volume"}, ""},
		{listIn{Kind: "server", Limit: 5}, "a b c d e"},
	} {
		if got := names(c.in); got != c.want {
			t.Errorf("%+v: %q, want %q", c.in, got, c.want)
		}
	}
	if !slices.Contains(f.asked, networks+"?name=web") {
		t.Errorf("the name was not left to Neutron: %v", f.asked)
	}
	_, err := list(ctx(t), s, listIn{Kind: "server", Limit: 4})
	failsWith(t, err, "precondition", "5 objects", "limit = 4")
	_, err = list(ctx(t), s, listIn{Kind: "server", Limit: 0})
	failsWith(t, err, "invalid_argument", "limit")
	_, err = list(ctx(t), s, listIn{Kind: "server", Limit: 9, Filter: map[string]string{"stauts": "ACTIVE"}})
	failsWith(t, err, "invalid_argument", "stauts")
	f.replies["GET /volume/v3/volumes/detail"] = []reply{{status: 403}}
	_, err = list(ctx(t), s, listIn{Kind: "volume", Limit: 9})
	failsWith(t, err, "forbidden")
}

func TestQuery(t *testing.T) {
	f := newFake(t)
	f.replies["GET /dns/v2/zones"] = []reply{{status: 200, body: `{"zones": [], "n": 12345678901234567890}`}, {status: 403}}
	s := f.session(t)
	out, err := query(ctx(t), s, queryIn{Service: "dns", Path: "v2/zones?limit=5"})
	if err != nil || !out.Exists || out.JSON != `{"zones": [], "n": 12345678901234567890}` || f.asked[0] != "GET /dns/v2/zones?limit=5" {
		t.Errorf("%+v, %v, %v", out, err, f.asked)
	}
	if out, err := query(ctx(t), s, queryIn{Service: "network", Path: "agents"}); err != nil || out.Exists {
		t.Errorf("%+v, %v", out, err)
	}
	_, err = query(ctx(t), s, queryIn{Service: "dns", Path: "v2/zones"})
	failsWith(t, err, "forbidden")
	_, err = query(ctx(t), s, queryIn{Service: "nothing", Path: "x"})
	failsWith(t, err, "not_found", "no service nothing")
	for _, p := range []string{"", "/limits", "a/../../b", "..", "%2e%2e/x", "https://example.org/x", "//example.org", "a#b", "%zz"} {
		_, err := query(ctx(t), s, queryIn{Service: "dns", Path: p})
		failsWith(t, err, "invalid_argument", "path")
	}
}
