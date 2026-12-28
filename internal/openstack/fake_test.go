package openstack

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

const (
	ours   = "11111111111111111111111111111111" // the project of the credential
	theirs = "22222222222222222222222222222222"
)

// reply is an answer that the fake gives once instead of its own.
type reply struct {
	status int
	body   string
	header map[string]string
	after  bool // the request is carried out first: its answer is lost
}

// fake is a cloud: Keystone, Nova, Neutron, Cinder and Glance at one address,
// each under a path of its own, as DevStack has them.
type fake struct {
	*httptest.Server
	mu      sync.Mutex
	objects map[string][]map[string]any // by service/collection, such as "network/networks"
	catalog []map[string]any
	project any
	pages   int                // the length of a page; 0 is no pages
	replies map[string][]reply // by "GET /network/v2.0/networks": given first, in order
	asked   []string           // the requests, but those to Keystone
	acts    []string           // what was asked of servers that changes whether they run
	ids     int                // of the objects made so far
	slow    int                // how many looks at a server or a volume show it on its way
	console string             // the log of every server
	fault   string             // new servers and volumes end in an error, which says this
	signed  int                // how many times somebody signed in
	valid   map[string]bool    // the tokens
	revoked []string
	auth    map[string]any // the body of the last sign-in
}

// roots are where each service of the fake answers.
var roots = map[string]string{"compute": "/compute/v2.1/", "network": "/network/v2.0/", "volume": "/volume/v3/", "image": "/image/v2/", "dns": "/dns/"}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := bare()
	f.Server = httptest.NewServer(f)
	t.Cleanup(f.Close)
	f.serve(f.URL)
	return f
}

func bare() *fake {
	return &fake{objects: map[string][]map[string]any{}, replies: map[string][]reply{}, valid: map[string]bool{}, project: map[string]any{"id": ours, "name": "lab"}}
}

// serve lists the services at base in the catalog, Neutron and Glance without
// a version as most clouds do.
func (f *fake) serve(base string) {
	for _, s := range []struct{ typ, path string }{
		{"compute", "/compute/v2.1"}, {"network", "/network"}, {"volumev2", "/old"}, {"block-storage", "/volume/v3"}, {"image", "/image"}, {"dns", "/dns"},
	} {
		f.catalog = append(f.catalog, service(s.typ, "RegionOne", base+s.path))
	}
}

func service(typ, region, address string) map[string]any {
	return map[string]any{"type": typ, "name": typ, "endpoints": []map[string]any{
		{"interface": "public", "region": region, "region_id": region, "url": address},
		{"interface": "internal", "region": region, "region_id": region, "url": address + "/internal"},
	}}
}

func (f *fake) add(collection string, objects ...map[string]any) {
	f.objects[collection] = append(f.objects[collection], objects...)
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/identity/v3/auth/tokens") {
		f.identity(w, r)
		return
	}
	call := r.Method + " " + r.URL.Path
	f.asked = append(f.asked, call+query1(r.URL))
	if rs := f.replies[call]; len(rs) > 0 {
		f.replies[call] = rs[1:]
		if rs[0].after {
			f.serveObjects(httptest.NewRecorder(), r)
		}
		for k, v := range rs[0].header {
			w.Header().Set(k, v)
		}
		w.WriteHeader(rs[0].status)
		_, _ = w.Write([]byte(rs[0].body))
		return
	}
	f.serveObjects(w, r)
}

// serveObjects answers for the services other than Keystone.
func (f *fake) serveObjects(w http.ResponseWriter, r *http.Request) {
	for service, root := range roots {
		if rest, ok := strings.CutPrefix(r.URL.Path, root); ok {
			if !f.valid[r.Header.Get("X-Auth-Token")] {
				answerWith(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"message": "The request you have made requires authentication."}})
				return
			}
			f.collection(w, r, service, rest)
			return
		}
	}
	http.NotFound(w, r)
}

func query1(u *url.URL) string {
	if u.RawQuery == "" {
		return ""
	}
	return "?" + u.RawQuery
}

func answerWith(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Openstack-Request-Id", "req-1")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// identity gives a token to who has the right secret, and ends one.
func (f *fake) identity(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		f.revoked = append(f.revoked, r.Header.Get("X-Subject-Token"))
		delete(f.valid, r.Header.Get("X-Subject-Token"))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.auth = body
	if b, _ := json.Marshal(body); !strings.Contains(string(b), `"right"`) {
		answerWith(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"message": "nope"}})
		return
	}
	f.signed++
	token := fmt.Sprintf("token-%d", f.signed)
	f.valid[token] = true
	w.Header().Set("X-Subject-Token", token)
	answerWith(w, http.StatusCreated, map[string]any{"token": map[string]any{
		"expires_at": time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000000Z"), "project": f.project, "catalog": f.catalog,
	}})
}

// collection answers for the objects of a service.
func (f *fake) collection(w http.ResponseWriter, r *http.Request, service, rest string) {
	if f.other(w, r, service, rest) {
		return
	}
	if r.Method != http.MethodGet {
		f.write(w, r, service, rest)
		return
	}
	if id, ok := strings.CutSuffix(strings.TrimPrefix(rest, "servers/"), "/os-volume_attachments"); ok {
		attached := []any{}
		for _, v := range f.objects["volume/volumes"] {
			for _, a := range object(v).objects("attachments") {
				if a.text("server_id") == id {
					attached = append(attached, map[string]any{"volumeId": v["id"], "device": a["device"]})
				}
			}
		}
		answerWith(w, http.StatusOK, map[string]any{"volumeAttachments": attached})
		return
	}
	if strings.HasPrefix(rest, "os-server-groups") && r.Header.Get("X-OpenStack-Nova-API-Version") != "2.15" {
		answerWith(w, http.StatusBadRequest, map[string]any{"badRequest": map[string]any{"message": "'soft-anti-affinity' is not one of ['affinity', 'anti-affinity']"}})
		return
	}
	f.settle(service, rest)
	for name, k := range kinds {
		if k.service != service {
			continue
		}
		if id, ok := strings.CutPrefix(rest, k.path+"/"); ok && id != "detail" {
			for _, o := range f.objects[service+"/"+k.path] {
				if k.idOf(o) == id {
					if k.one != "" {
						o = map[string]any{k.one: o}
					}
					answerWith(w, http.StatusOK, o)
					return
				}
			}
			answerWith(w, http.StatusNotFound, map[string]any{"itemNotFound": map[string]any{"code": 404, "message": "no " + name}})
			return
		}
		if want := k.list; rest == want || want == "" && rest == k.path {
			f.many(w, r, k, service)
			return
		}
	}
	answerWith(w, http.StatusNotFound, map[string]any{"message": "no such path"})
}

// many answers with a list, a page at a time.
func (f *fake) many(w http.ResponseWriter, r *http.Request, k kind, service string) {
	q := r.URL.Query()
	all := slices.Clone(f.objects[service+"/"+k.path])
	if n := q.Get("name"); n != "" && (k.byName || k.match) {
		n = strings.Trim(strings.ReplaceAll(n, `\`, ""), "^$")
		all = slices.DeleteFunc(all, func(o map[string]any) bool { return o["name"] != n })
	}
	if d := q.Get("device_id"); d != "" {
		all = slices.DeleteFunc(all, func(o map[string]any) bool { return o["device_id"] != d })
	}
	from, _ := strconv.Atoi(q.Get("marker"))
	page := all[min(from, len(all)):]
	out := map[string]any{}
	if f.pages > 0 && len(page) > f.pages {
		page = page[:f.pages]
		q.Set("marker", strconv.Itoa(from+f.pages))
		if service == "image" {
			out["next"] = "/v2/images?" + q.Encode()
		} else { // the address of a proxy that knows no better
			out[k.many+"_links"] = []map[string]any{{"rel": "previous", "href": "x"}, {"rel": "next", "href": "http://192.0.2.1:9696/v2.0/x?" + q.Encode()}}
		}
	}
	if k.id == "name" {
		page = slices.Clone(page)
		for i, o := range page {
			page[i] = map[string]any{k.one: o}
		}
	}
	if page == nil {
		page = []map[string]any{}
	}
	out[k.many] = page
	answerWith(w, http.StatusOK, out)
}

// login are the arguments that the fake accepts.
func (f *fake) login() connectIn {
	return connectIn{AuthURL: f.URL + "/identity/v3", CredentialID: "cred", CredentialSecret: sdk.Secret("right"), Interface: "public", Timeout: 10 * time.Second}
}

// session is one that is connected to the fake.
func (f *fake) session(t *testing.T, change ...func(*connectIn)) *session {
	t.Helper()
	in := f.login()
	for _, c := range change {
		c(&in)
	}
	s, err := connect(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// ctx is the context that an operation gets.
func ctx(t *testing.T) sdk.Ctx {
	t.Helper()
	return sdk.Ctx{Context: t.Context()}
}

// obj is an object of the project.
func obj(id, name string, more ...map[string]any) map[string]any {
	o := map[string]any{"id": id, "name": name, "project_id": ours}
	for _, m := range more {
		maps.Copy(o, m)
	}
	return o
}
