package openstack

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// other answers for two collections that the plugin has no operation for: the
// zones of Designate, bare and changed with PATCH, and the address scopes of
// Neutron, wrapped and changed with PUT.
func (f *fake) other(w http.ResponseWriter, r *http.Request, service, rest string) bool {
	k, update := kind{}, ""
	switch {
	case service == "dns" && strings.HasPrefix(rest, "v2/zones"):
		k, update = kind{path: "v2/zones", many: "zones"}, http.MethodPatch
	case service == "network" && strings.HasPrefix(rest, "address-scopes"):
		k, update = kind{path: "address-scopes", many: "address_scopes", one: "address_scope"}, http.MethodPut
	default:
		return false
	}
	at := service + "/" + k.path
	id := strings.TrimPrefix(strings.TrimPrefix(rest, k.path), "/")
	in := map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if k.one != "" {
		in, _ = in[k.one].(map[string]any)
	}
	i := slices.IndexFunc(f.objects[at], func(o map[string]any) bool { return o["id"] == id })
	switch {
	case id == "" && r.Method == http.MethodGet:
		all := f.objects[at]
		out := map[string]any{k.many: []any{}, "links": map[string]any{"self": "x"}}
		if from := r.URL.Query().Get("marker"); from == "" && len(all) > 1 && f.pages == 1 {
			out[k.many], out["links"] = all[:1], map[string]any{"next": "http://192.0.2.1/v2/zones?marker=1"}
		} else if from == "1" {
			out[k.many] = all[1:]
		} else if len(all) > 0 {
			out[k.many] = all
		}
		answerWith(w, http.StatusOK, out)
	case id == "" && r.Method == http.MethodPost:
		o := map[string]any{"id": f.next(), "project_id": ours}
		maps.Copy(o, in)
		f.add(at, o)
		answerWith(w, http.StatusCreated, k.wrap(o))
	case i < 0:
		answerWith(w, http.StatusNotFound, map[string]any{"message": "not there"})
	case r.Method == http.MethodGet:
		answerWith(w, http.StatusOK, k.wrap(f.objects[at][i]))
	case r.Method == update:
		maps.Copy(f.objects[at][i], in)
		answerWith(w, http.StatusOK, k.wrap(f.objects[at][i]))
	case r.Method == http.MethodDelete:
		f.objects[at] = slices.Delete(f.objects[at], i, i+1)
		w.WriteHeader(http.StatusNoContent)
	default:
		answerWith(w, http.StatusMethodNotAllowed, map[string]any{"message": "not allowed"})
	}
	return true
}

func TestGenericIdempotent(t *testing.T) {
	f := newFake(t)
	t.Setenv("OS_SECRET", "right")
	os := fmt.Sprintf(`openstack.connect(auth_url = %q, credential_id = "cred", credential_secret = secret("env:OS_SECRET"), owner = "lab")`, f.URL+"/identity/v3")
	for _, call := range []string{
		`openstack.object(%s, service = "dns", path = "v2/zones", name = "example.org.", update = "PATCH", body = json.encode({"email": "a@example.org", "ttl": 3600}), create_body = json.encode({"tags": ["sidera:lab"]}))`,
		`openstack.object(%s, service = "dns", path = "v2/zones/", name = "example.org.", update = "PATCH", body = json.encode({"ttl": 60}))`,
		`openstack.object(%s, service = "dns", path = "v2/zones", name = "example.org.", state = "absent")`,
		`openstack.object(%s, service = "network", path = "address-scopes", name = "lab", key = "address_scope", body = json.encode({"shared": False}), create_body = json.encode({"ip_version": 4, "tags": ["sidera:lab"]}))`,
		`openstack.object(%s, service = "network", path = "address-scopes", name = "lab", key = "address_scope", body = json.encode({"shared": True}))`,
	} {
		sdktest.Idempotent(t, Plugin(), sdktest.Shell{}, fmt.Sprintf(call, os))
	}
	if n := len(f.objects["dns/v2/zones"]); n != 0 {
		t.Errorf("%d zones are left", n)
	}
	if o := f.look("network/address-scopes", "lab"); o["shared"] != true || o["ip_version"] != 4.0 {
		t.Errorf("%v", o)
	}
}

func TestGenericRefused(t *testing.T) {
	f := newFake(t)
	f.pages = 1
	f.add("dns/v2/zones", obj("a", "one."), obj("b", "two."))
	s := f.session(t, owner("lab"))
	const zones = "v2/zones"
	keep := func(in genericIn) error {
		if in.Service == "" {
			in.Service = "dns"
		}
		if in.Path == "" {
			in.Path = zones
		}
		in.Update = "PUT"
		return errOf(generic(ctx(t), s, in, true))
	}
	for name, c := range map[string]struct {
		in        genericIn
		kind, say string
	}{
		"a path that leaves":  {genericIn{Path: "../x", Name: "a"}, "invalid_argument", "path"},
		"a query":             {genericIn{Path: "v2/zones?x=1", Name: "a"}, "invalid_argument", "without a query"},
		"not JSON":            {genericIn{Name: "a", Body: "{"}, "invalid_argument", "body: want a JSON object"},
		"more than one":       {genericIn{Name: "a", Body: "{} {}"}, "invalid_argument", "body: want"},
		"a list":              {genericIn{Name: "a", Create: "[]"}, "invalid_argument", "create_body: want"},
		"null":                {genericIn{Name: "a", Body: "null"}, "invalid_argument", "body: want"},
		"a name":              {genericIn{Name: "a", Body: `{"name": "b"}`}, "invalid_argument", "argument name"},
		"no name":             {genericIn{}, "invalid_argument", "is empty"},
		"no such service":     {genericIn{Service: "x", Name: "a"}, "not_found", "no service x"},
		"no such collection":  {genericIn{Path: "x", Name: "a"}, "not_found", "no such path"},
		"an ID":               {genericIn{Name: id1}, "not_found", "give a name"},
		"change without mark": {genericIn{Name: "two.", Body: `{"ttl": 1}`}, "precondition", "owner lab"},
		"delete without mark": {genericIn{Name: "two.", State: "absent"}, "precondition", "owner lab"},
	} {
		t.Run(name, func(t *testing.T) { failsWith(t, keep(c.in), c.kind, c.say) })
	}
	f.look("dns/v2/zones", "two.")["tags"] = []any{"sidera:lab"}
	failsWith(t, keep(genericIn{Name: "two.", Body: `{"ttl": 1}`}), "openstack", "405", "change v2/zones two.")
	if err := keep(genericIn{Name: "two.", Body: `{"id": "b"}`}); err != nil { // as it is
		t.Error(err)
	}
	f.replies["GET /dns/v2/zones"] = []reply{{status: 200, body: `{"zones": [], "links": []}`}}
	failsWith(t, keep(genericIn{Name: "two."}), "openstack", "links")
}

// A creation is not sent again, and an object that is there after one whose
// answer is lost is its own.
func TestBorn(t *testing.T) {
	const post = "POST /dns/v2/zones"
	f := newFake(t)
	s := f.session(t)
	in := genericIn{Service: "dns", Path: "v2/zones", Name: "a."}
	f.replies[post] = []reply{{status: 502, after: true}, {status: 502}, {status: 400, body: `{"message": "bad email"}`}, {status: 201}, {status: 201}, {status: 500}}
	if p, err := generic(ctx(t), s, in, true); err != nil || p.Out.ID == "" {
		t.Errorf("%+v, %v", p, err)
	}
	in.Name = "b."
	failsWith(t, errOf(generic(ctx(t), s, in, true)), "openstack", "502", "create v2/zones b.")
	failsWith(t, errOf(generic(ctx(t), s, in, true)), "openstack", "bad email")
	failsWith(t, errOf(generic(ctx(t), s, in, true)), "concurrent_modification")
	f.replies["GET /dns/v2/zones"] = []reply{{status: 200, body: `{"zones": []}`}, {status: 403}}
	failsWith(t, errOf(generic(ctx(t), s, in, true)), "forbidden")
	if n := strings.Count(strings.Join(f.asked, "\n"), post); n != 5 {
		t.Errorf("%d creations were sent", n)
	}
}
