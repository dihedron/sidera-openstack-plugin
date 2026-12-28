package openstack

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

// maxPages is how many pages of a list the plugin reads before it says that
// something is wrong: a cloud that answers forever must not hang a run.
const maxPages = 1000

// object is an object as the API gives it, with its numbers as json.Number.
type object map[string]any

// text is a field of the object as text, and "" if it has none.
func (o object) text(field string) string {
	switch v := o[field].(type) {
	case nil:
		return ""
	case string:
		return v
	case bool, json.Number:
		return fmt.Sprint(v)
	}
	b, _ := json.Marshal(o[field]) // it came from JSON
	return string(b)
}

// objects is a field of the object that is a list of objects.
func (o object) objects(field string) []object {
	list, _ := o[field].([]any)
	var out []object
	for _, v := range list {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// kind is where the API has a kind of object, and what is particular to it.
type kind struct {
	service string
	path    string // the collection
	list    string // the path of the list with every field, if it is another
	many    string // the key of a list in an answer
	one     string // the key of one object in an answer; "" if it is the answer
	id      string // the field that is the ID; default id
	name    string // the field that is the name; default name
	byName  bool   // ?name= gives the objects with exactly that name
	match   bool   // ?name= gives the objects whose name matches a regular expression
	shared  bool   // a project uses those of others: the lookup sees them all
}

var kinds = map[string]kind{
	"network":        {service: "network", path: "networks", many: "networks", one: "network", byName: true, shared: true},
	"subnet":         {service: "network", path: "subnets", many: "subnets", one: "subnet", byName: true, shared: true},
	"router":         {service: "network", path: "routers", many: "routers", one: "router", byName: true},
	"security_group": {service: "network", path: "security-groups", many: "security_groups", one: "security_group", byName: true},
	"port":           {service: "network", path: "ports", many: "ports", one: "port", byName: true},
	"floating_ip":    {service: "network", path: "floatingips", many: "floatingips", one: "floatingip", name: "description"},
	"key_pair":       {service: "compute", path: "os-keypairs", many: "keypairs", one: "keypair", id: "name"},
	"server_group":   {service: "compute", path: "os-server-groups", many: "server_groups", one: "server_group"},
	"server":         {service: "compute", path: "servers", list: "servers/detail", many: "servers", one: "server", match: true},
	"flavor":         {service: "compute", path: "flavors", list: "flavors/detail", many: "flavors", one: "flavor", shared: true},
	"volume":         {service: "volume", path: "volumes", list: "volumes/detail", many: "volumes", one: "volume", byName: true},
	"image":          {service: "image", path: "images", many: "images", byName: true, shared: true},
}

func (k kind) idOf(o object) string {
	if k.id != "" {
		return o.text(k.id)
	}
	return o.text("id")
}

func (k kind) nameOf(o object) string {
	if k.name != "" {
		return o.text(k.name)
	}
	return o.text("name")
}

// named is the query that asks for the objects with a name, as far as the
// service can choose them; the caller still compares the names.
func (k kind) named(name string) url.Values {
	switch {
	case k.byName:
		return url.Values{"name": {name}}
	case k.match:
		return url.Values{"name": {"^" + regexp.QuoteMeta(name) + "$"}}
	}
	return nil
}

// uuid is what an ID looks like; those of flavors may be anything, and find
// compares them in the list.
var uuid = regexp.MustCompile(`^[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}$`)

// find gives the object of a kind that has ref as its ID or its name, and nil
// if there is none. Two with that name are the error ambiguous, with their
// IDs: to take the first one would change the wrong object one day.
func (s *session) find(ctx context.Context, name, ref string) (object, error) {
	return s.search(ctx, kinds[name], name, ref)
}

// search is find for a kind that the caller may have changed, such as one
// that leaves out what others share.
func (s *session) search(ctx context.Context, k kind, name, ref string) (object, error) {
	if ref == "" {
		return nil, sdk.Errorf("invalid_argument", "the name of the %s is empty", title(name))
	}
	if uuid.MatchString(ref) || k.id == "name" {
		o, err := s.read(ctx, k, ref)
		if o.gone() {
			return nil, err
		}
		if err != nil || o != nil || k.id == "name" {
			return o, err
		}
	}
	all, err := s.all(ctx, k, k.named(ref))
	if err != nil {
		return nil, err
	}
	var found []object
	for _, o := range all {
		switch {
		case !k.shared && !s.own(o), o.gone():
		case k.idOf(o) == ref:
			return o, nil // an ID wins over the same text as a name
		case k.nameOf(o) == ref, o.text("floating_ip_address") == ref:
			found = append(found, o)
		}
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return found[0], nil
	}
	ids := make([]string, len(found))
	for i, o := range found {
		ids[i] = k.idOf(o)
	}
	slices.Sort(ids)
	return nil, sdk.Errorf("ambiguous", "%s %s: %d have this name: use the ID, one of %s", title(name), ref, len(ids), strings.Join(ids, ", "))
}

// own says whether an object is of the session's project: an administrator
// sees those of every project. An object that does not say is.
func (s *session) own(o object) bool {
	for _, f := range []string{"project_id", "tenant_id", "os-vol-tenant-attr:tenant_id"} {
		if p := o.text(f); p != "" {
			return p == s.project
		}
	}
	return true
}

// gone says whether a server is deleted although Nova still shows it: for a
// moment after the deletion, or for days where the cloud keeps deleted servers
// to restore them.
func (o object) gone() bool {
	return o.text("status") == "DELETED" || o.text("status") == "SOFT_DELETED"
}

// title is a kind as a person writes it.
func title(name string) string { return strings.ReplaceAll(name, "_", " ") }

// read gives the object with an ID, and nil if there is none.
func (s *session) read(ctx context.Context, k kind, id string) (object, error) {
	path := k.path + "/" + url.PathEscape(id)
	var o object
	err := s.get(ctx, k.service, path, &o)
	switch {
	case status(err) == http.StatusNotFound:
		return nil, nil
	case err != nil:
		return nil, err
	case k.one == "":
		return o, nil
	}
	in, ok := o[k.one].(map[string]any)
	if !ok {
		return nil, sdk.Errorf("openstack", "%s: GET %s /%s: the answer has no %s", s.base, k.service, path, k.one)
	}
	return in, nil
}

// all gives every object of a kind that the query selects, from all pages.
func (s *session) all(ctx context.Context, k kind, q url.Values) ([]object, error) {
	path := k.path
	if k.list != "" {
		path = k.list
	}
	var out []object
	for range maxPages {
		at := path
		if len(q) > 0 {
			at += "?" + q.Encode()
		}
		var page map[string]json.RawMessage
		if err := s.get(ctx, k.service, at, &page); err != nil {
			return nil, err
		}
		items, next, err := k.page(page)
		if err != nil {
			return nil, sdk.Errorf("openstack", "%s: GET %s /%s: %v", s.base, k.service, at, err)
		}
		out = append(out, items...)
		if next == nil {
			return out, nil
		}
		q = next
	}
	return nil, sdk.Errorf("openstack", "%s: GET %s /%s: more than %d pages", s.base, k.service, path, maxPages)
}

// page reads one page of a list: its objects, and the query of the next page,
// nil if it is the last. Only the query of the link is used: behind a proxy
// the rest is often an address that nobody can reach, or one without TLS.
func (k kind) page(page map[string]json.RawMessage) ([]object, url.Values, error) {
	var items []object
	raw, ok := page[k.many]
	if !ok {
		return nil, nil, fmt.Errorf("the answer has no %s", k.many)
	}
	if err := decode(raw, &items); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", k.many, err)
	}
	if k.id == "name" { // Nova wraps each key pair of the list once more
		for i, o := range items {
			if in, ok := o[k.one].(map[string]any); ok {
				items[i] = in
			}
		}
	}
	next := ""
	if raw := page["next"]; raw != nil { // Glance
		if err := decode(raw, &next); err != nil {
			return nil, nil, fmt.Errorf("next: %w", err)
		}
	}
	if raw := page[k.many+"_links"]; raw != nil {
		var links []struct{ Rel, Href string }
		if err := decode(raw, &links); err != nil {
			return nil, nil, fmt.Errorf("%s_links: %w", k.many, err)
		}
		for _, l := range links {
			if l.Rel == "next" {
				next = l.Href
			}
		}
	}
	if raw := page["links"]; raw != nil { // Designate
		var links struct{ Next string }
		if err := decode(raw, &links); err != nil {
			return nil, nil, fmt.Errorf("links: %w", err)
		}
		next = links.Next
	}
	if next == "" {
		return items, nil, nil
	}
	u, err := url.Parse(next)
	if err != nil || u.Query().Get("marker") == "" {
		return nil, nil, fmt.Errorf("the link to the next page has no marker")
	}
	return items, u.Query(), nil
}

type infoIn struct {
	Kind string `sidera:"kind,required,enum=network|subnet|router|security_group|port|floating_ip|key_pair|volume|server_group|server|image|flavor" doc:"what to read"`
	Name string `sidera:"name,required" doc:"its name or its ID; for a floating_ip its description, its address or its ID"`
}

type objectOut struct {
	Exists bool   `sidera:"exists" doc:"the object is there"`
	ID     string `sidera:"id,known_after_apply" doc:"its ID; for a key_pair its name"`
	// Address saves the course from taking the JSON apart for what it most
	// often wants of these two kinds.
	Address string `sidera:"address,known_after_apply" doc:"the address of a floating_ip, or the first one of a port; empty for the other kinds"`
	JSON    string `sidera:"json,known_after_apply" doc:"the object as OpenStack gives it, for json.decode"`
}

// out is an object as an operation gives it back; nil is one that is absent.
func (k kind) out(o object) (objectOut, error) {
	if o == nil {
		return objectOut{}, nil
	}
	b, err := json.Marshal(o)
	address := o.text("floating_ip_address")
	for _, a := range o.objects("fixed_ips") {
		if address == "" {
			address = a.text("ip_address")
		}
	}
	return objectOut{Exists: true, ID: k.idOf(o), Address: address, JSON: string(b)}, err
}

func info(ctx sdk.Ctx, s *session, in infoIn) (objectOut, error) {
	o, err := s.find(ctx, in.Kind, in.Name)
	if err != nil {
		return objectOut{}, err
	}
	return kinds[in.Kind].out(o)
}

type listIn struct {
	Kind   string            `sidera:"kind,required,enum=network|subnet|router|security_group|port|floating_ip|key_pair|volume|server_group|server|image|flavor" doc:"what to list"`
	Filter map[string]string `sidera:"filter" doc:"fields of the object and the value that each must have, such as {\"status\": \"ACTIVE\"}; {} lists all"`
	Limit  int               `sidera:"limit,default=1000" doc:"how many objects the course expects at most; more are an error"`
}

type listOut struct {
	Count int    `sidera:"count" doc:"how many there are"`
	JSON  string `sidera:"json" doc:"the objects as OpenStack gives them, a list for json.decode, in the order of their names"`
}

// list compares the filter here, field by field, and does not leave it to the
// cloud: Nova ignores a filter that it does not know, and reads a name as a
// regular expression, so the course would get more than it asked for.
func list(ctx sdk.Ctx, s *session, in listIn) (listOut, error) {
	if in.Limit < 1 {
		return listOut{}, sdk.Errorf("invalid_argument", "limit %d: want 1 or more", in.Limit)
	}
	k := kinds[in.Kind]
	var q url.Values
	if name, ok := in.Filter["name"]; ok {
		q = k.named(name)
	}
	all, err := s.all(ctx, k, q)
	if err != nil {
		return listOut{}, err
	}
	found := []object{} // not nil: json gives []
	for _, field := range slices.Sorted(maps.Keys(in.Filter)) {
		if len(all) > 0 && !slices.ContainsFunc(all, func(o object) bool { _, ok := o[field]; return ok }) {
			return listOut{}, sdk.Errorf("invalid_argument", "filter: a %s has no field %q", title(in.Kind), field)
		}
	}
	for _, o := range all {
		if matches(o, in.Filter) {
			found = append(found, o)
		}
	}
	if len(found) > in.Limit {
		return listOut{}, sdk.Errorf("precondition", "%d objects of the kind %s, more than limit = %d: give a filter, or a higher limit", len(found), in.Kind, in.Limit)
	}
	slices.SortFunc(found, func(a, b object) int {
		return strings.Compare(k.nameOf(a)+"\x00"+k.idOf(a), k.nameOf(b)+"\x00"+k.idOf(b))
	})
	b, err := json.Marshal(found)
	return listOut{Count: len(found), JSON: string(b)}, err
}

// matches says whether every field of the filter has its value.
func matches(o object, filter map[string]string) bool {
	for field, want := range filter {
		if o.text(field) != want {
			return false
		}
	}
	return true
}

type queryIn struct {
	Service string `sidera:"service,required" doc:"compute, network, volume, image, or the type of another service in the catalog, such as dns"`
	Path    string `sidera:"path,required" doc:"a path under the address of the service, such as limits; it may have a query"`
}

type queryOut struct {
	Exists bool   `sidera:"exists" doc:"the path is there"`
	JSON   string `sidera:"json" doc:"the answer, for json.decode"`
}

func query(ctx sdk.Ctx, s *session, in queryIn) (queryOut, error) {
	if err := relative(in.Path); err != nil {
		return queryOut{}, err
	}
	var raw json.RawMessage
	err := s.get(ctx, in.Service, in.Path, &raw)
	if status(err) == http.StatusNotFound {
		return queryOut{}, nil
	}
	return queryOut{Exists: err == nil, JSON: string(raw)}, err
}

// relative refuses a path that would leave the address of the service.
func relative(path string) error {
	u, err := url.Parse(path)
	if err != nil || path == "" || u.IsAbs() || u.Host != "" || u.Fragment != "" || strings.HasPrefix(path, "/") ||
		slices.ContainsFunc(strings.Split(u.Path, "/"), func(p string) bool { return p == ".." || p == "." }) {
		return sdk.Errorf("invalid_argument", "path %q: want one under the address of the service, without a slash in front, such as limits", path)
	}
	return nil
}
