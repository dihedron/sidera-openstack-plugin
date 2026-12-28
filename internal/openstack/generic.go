package openstack

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type genericIn struct {
	Service string `sidera:"service,required" doc:"compute, network, volume, image, or the type of another service in the catalog, such as dns"`
	Path    string `sidera:"path,required" doc:"the collection under the address of the service, such as v2/lbaas/loadbalancers"`
	Name    string `sidera:"name,required" doc:"the name of the object, or the ID of one that is there"`
	State   string `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	Key     string `sidera:"key" doc:"the word that the API puts around one object, such as loadbalancer; default: none"`
	Body    string `sidera:"body" doc:"the object without its name, as json.encode gives it; only its fields are compared, and changed"`
	Create  string `sidera:"create_body" doc:"fields sent only when the object is made, as json.encode gives them; never compared or changed"`
	Update  string `sidera:"update,enum=PUT|PATCH,default=PUT" doc:"how the API changes an object"`
}

// jsonObject reads a JSON object that a course gives; an empty text is one
// without fields.
func jsonObject(arg, text string) (object, error) {
	o := object{}
	if strings.TrimSpace(text) == "" {
		return o, nil
	}
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	err := d.Decode(&o)
	if err == nil && d.More() {
		err = io.ErrUnexpectedEOF
	}
	switch {
	case err != nil || o == nil:
		return nil, sdk.Errorf("invalid_argument", "%s: want a JSON object, as json.encode gives it for a dict", arg)
	case o["name"] != nil:
		return nil, sdk.Errorf("invalid_argument", "%s: the name is the argument name", arg)
	}
	return o, nil
}

// generic keeps an object of a collection that has no operation of its own
// and follows the common pattern of OpenStack: GET with ?name=, POST, PUT or
// PATCH, and DELETE.
func generic(ctx sdk.Ctx, s *session, in genericIn, write bool) (sdk.Plan[objectOut], error) {
	none := sdk.Plan[objectOut]{}
	if err := relative(in.Path); err != nil {
		return none, err
	}
	if strings.Contains(in.Path, "?") {
		return none, sdk.Errorf("invalid_argument", "path %q: want a collection, without a query", in.Path)
	}
	want, err := jsonObject("body", in.Body)
	if err != nil {
		return none, err
	}
	once, err := jsonObject("create_body", in.Create)
	if err != nil {
		return none, err
	}
	collection := strings.TrimSuffix(in.Path, "/")
	k := kind{service: in.Service, path: collection, many: strings.ReplaceAll(path.Base(collection), "-", "_"), one: in.Key, byName: true}
	what := collection + " " + in.Name
	o, err := s.search(ctx, k, collection, in.Name)
	switch {
	case err != nil:
		return none, err
	case o == nil && in.State == "absent":
		return none, nil
	case o == nil:
		return s.makeGeneric(ctx, k, what, in.Name, want, once, write)
	case in.State == "absent":
		if err := s.owns(what, o); err != nil {
			return none, err
		}
		p := sdk.Plan[objectOut]{Changed: true, Diff: "- " + what + "\n"}
		if write {
			err = s.remove(ctx, k, o)
		}
		return p, within("delete "+what, err)
	}
	body, diff := object{}, ""
	for _, f := range slices.Sorted(maps.Keys(want)) {
		if !same(want[f], o[f], false) {
			body[f] = want[f]
			diff += "- " + f + ": " + show(o[f]) + "\n+ " + f + ": " + show(want[f]) + "\n"
		}
	}
	if diff == "" {
		out, err := k.out(o)
		return sdk.Plan[objectOut]{Out: out}, err
	}
	if err := s.owns(what, o); err != nil {
		return none, err
	}
	p := sdk.Plan[objectOut]{Changed: true, Diff: "~ " + what + "\n" + diff, Out: objectOut{Exists: true}}
	if !write {
		return p, nil
	}
	if _, err := s.do(ctx, in.Update, k.service, k.at(o), k.wrap(body), nil); err != nil {
		return p, within("change "+what, err)
	}
	return s.result(ctx, k, o, p)
}

// wrap is the body of a request about one object.
func (k kind) wrap(o object) any {
	if k.one == "" {
		return o
	}
	return map[string]any{k.one: o}
}

// makeGeneric creates an object with the fields of want and once.
func (s *session) makeGeneric(ctx context.Context, k kind, what, name string, want, once object, write bool) (sdk.Plan[objectOut], error) {
	if uuid.MatchString(name) {
		return sdk.Plan[objectOut]{}, sdk.Errorf("not_found", "there is no %s: to make one, give a name", what)
	}
	body := maps.Clone(once)
	maps.Copy(body, want)
	diff := "+ " + what + "\n"
	for _, f := range slices.Sorted(maps.Keys(body)) {
		diff += "+ " + f + ": " + show(body[f]) + "\n"
	}
	body["name"] = name
	p := sdk.Plan[objectOut]{Changed: true, Diff: diff, Out: objectOut{Exists: true}}
	if !write {
		return p, nil
	}
	_, err := s.do(ctx, http.MethodPost, k.service, k.path, k.wrap(body), nil)
	o, err := s.born(ctx, k, name, err)
	if err != nil {
		return p, within("create "+what, err)
	}
	p.Out, err = k.out(o)
	return p, err
}

// born gives the object that a creation has just made, whose kind takes no
// key of the call. There was none of this name just before, so one that is
// there now is this one, whether or not the answer came. err is that of the
// request: a refusal stays one.
func (s *session) born(ctx context.Context, k kind, name string, err error) (object, error) {
	if c := status(err); c >= 400 && c < 500 {
		return nil, err
	}
	o, lost := s.search(ctx, k, k.path, name)
	switch {
	case lost == nil && o != nil:
		return o, nil
	case err != nil:
		return nil, err
	case lost != nil:
		return nil, lost
	}
	return nil, sdk.Errorf("concurrent_modification", "somebody deleted it meanwhile")
}
