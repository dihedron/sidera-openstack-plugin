package openstack

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

const (
	// ownerTag starts the tag of what an owner made.
	ownerTag = "sidera:"
	// halfMade starts the description of an object that is not finished yet;
	// the key of the call that makes it follows. Neutron takes no tag with a
	// creation, so this is how a call that is repeated finds what it made.
	halfMade = "sidera call "
)

// field is one thing that a course asks of an object.
type field struct {
	arg     string // the argument, for messages
	name    string // the field of the API
	value   any
	fixed   bool // only the creation sets it
	ordered bool // a list whose order matters
}

// optional adds to fields the one of an argument, if the course gives it.
func optional[T any](fields []field, arg, name string, value *T) []field {
	if value == nil {
		return fields
	}
	return append(fields, field{arg: arg, name: name, value: *value})
}

// want is what a course asks of an object of Neutron.
type want struct {
	kind        string
	name        string
	present     bool
	description *string // nil: as it is
	fields      []field
	missing     string // the arguments that a creation needs and that are not given
	// parts keeps what belongs to the object and has requests of its own, such
	// as the rules of a security group. It gives the difference, and with write
	// removes it. The object is nil when it is still to be made.
	parts func(ctx context.Context, o object, write bool) (string, error)
	// empty takes away, before the object is deleted, what would forbid it.
	empty func(ctx context.Context, o object) error
}

// ensure brings an object to what w asks or, without write, says what it
// would change. key is that of the call.
func (s *session) ensure(ctx context.Context, key string, w want, write bool) (sdk.Plan[objectOut], error) {
	k := kinds[w.kind]
	k.shared = false // a course reads what others share, and never changes it
	what := title(w.kind) + " " + w.name
	if key == "" { // no engine gives none; an empty one would find what it must not
		key = rand.Text()
	}
	o, err := s.search(ctx, k, w.kind, w.name)
	if err == nil && o == nil && w.present && k.name != "" {
		o, err = s.called(ctx, k, w, key) // what is found by its description has no name before it is finished
	}
	if err != nil {
		return sdk.Plan[objectOut]{}, err
	}
	switch {
	case o == nil && !w.present:
		return sdk.Plan[objectOut]{}, nil
	case o == nil:
		return s.make(ctx, k, what, key, w, write)
	case !w.present:
		if err := s.owns(what, o); err != nil {
			return sdk.Plan[objectOut]{}, err
		}
		p := sdk.Plan[objectOut]{Changed: true, Diff: "- " + what + "\n"}
		if write {
			err = s.remove(ctx, k, w, o)
		}
		return p, within("delete "+what, err)
	}
	if half, ok := strings.CutPrefix(o.text("description"), halfMade); ok {
		if half != key {
			return sdk.Plan[objectOut]{}, sdk.Errorf("precondition", "%s is half made: a run that made it was cut short, or is at work now. If none is, delete it (its ID is %s)", what, k.idOf(o))
		}
		p := sdk.Plan[objectOut]{Changed: true, Diff: "+ " + what + "\n", Out: objectOut{Exists: true}}
		if !write {
			return p, nil
		}
		if err := s.finish(ctx, k, w, o); err != nil {
			return p, within("finish "+what, err)
		}
		// the parts, and what the course asks now, are for the lines below
		if o, err = s.read(ctx, k, k.idOf(o)); err != nil || o == nil {
			return p, cmp.Or(err, sdk.Errorf("concurrent_modification", "%s: somebody deleted it meanwhile", what))
		}
		later, err := s.change(ctx, k, what, w, o, write)
		p.Diff += later.Diff
		p.Out = later.Out
		return p, err
	}
	return s.change(ctx, k, what, w, o, write)
}

// within says what was being done when err happened; nil stays nil.
func within(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", what, err)
}

// owns refuses to change what lacks the mark of the endpoint's owner.
func (s *session) owns(what string, o object) error {
	if s.in.Owner == "" {
		return nil
	}
	if tags, _ := o["tags"].([]any); slices.Contains(tags, any(ownerTag+s.in.Owner)) {
		return nil
	}
	return sdk.Errorf("precondition", "%s lacks the tag %s%s: the course does not own it, so it neither changes nor deletes it", what, ownerTag, s.in.Owner)
}

// change brings an object that is there to what w asks.
func (s *session) change(ctx context.Context, k kind, what string, w want, o object, write bool) (sdk.Plan[objectOut], error) {
	none := sdk.Plan[objectOut]{}
	fields := optional(slices.Clone(w.fields), "description", "description", w.description)
	body := map[string]any{}
	diff := ""
	for _, f := range fields {
		wanted, err := plain(f.value)
		if err != nil {
			return none, within(f.arg, err)
		}
		if same(wanted, o[f.name], f.ordered) {
			continue
		}
		if f.fixed {
			return none, sdk.Errorf("precondition", "%s: %s is %s, not %s, and only its creation sets it: delete it first to make it anew", what, f.arg, show(o[f.name]), show(wanted))
		}
		body[f.name] = f.value
		diff += "- " + f.arg + ": " + show(o[f.name]) + "\n+ " + f.arg + ": " + show(wanted) + "\n"
	}
	parts := ""
	if w.parts != nil {
		var err error
		if parts, err = w.parts(ctx, o, false); err != nil {
			return none, within(what, err)
		}
	}
	if diff+parts == "" {
		out, err := k.out(o)
		return sdk.Plan[objectOut]{Out: out}, err
	}
	if err := s.owns(what, o); err != nil {
		return none, err
	}
	p := sdk.Plan[objectOut]{Changed: true, Diff: "~ " + what + "\n" + diff + parts, Out: objectOut{Exists: true}}
	if !write {
		return p, nil
	}
	if len(body) > 0 {
		var header map[string]string
		if r := o.text("revision_number"); r != "" {
			header = map[string]string{"If-Match": "revision_number=" + r}
		}
		if _, err := s.do(ctx, http.MethodPut, k.service, k.at(o), map[string]any{k.one: body}, header); err != nil {
			return p, within("change "+what, err)
		}
	}
	if parts != "" {
		if _, err := w.parts(ctx, o, true); err != nil {
			return p, within("change "+what, err)
		}
	}
	return s.result(ctx, k, o, p)
}

// result reads an object again after its last change, for the output.
func (s *session) result(ctx context.Context, k kind, o object, p sdk.Plan[objectOut]) (sdk.Plan[objectOut], error) {
	o, err := s.read(ctx, k, k.idOf(o))
	if err != nil {
		return p, err
	}
	p.Out, err = k.out(o)
	return p, err
}

// at is the path of an object.
func (k kind) at(o object) string { return k.path + "/" + url.PathEscape(k.idOf(o)) }

// make creates the object: with the key of the call as its description, then
// its tag, and at last the description that the course gives. A run that is
// cut short in between leaves an object that the same call finds again.
func (s *session) make(ctx context.Context, k kind, what, key string, w want, write bool) (sdk.Plan[objectOut], error) {
	none := sdk.Plan[objectOut]{}
	if uuid.MatchString(w.name) {
		return none, sdk.Errorf("not_found", "there is no %s with this ID: to make one, give a name", what)
	}
	if w.missing != "" {
		return none, sdk.Errorf("invalid_argument", "%s does not exist, and to make it %s", what, w.missing)
	}
	body := map[string]any{"description": halfMade + key}
	if k.name == "" {
		body["name"] = w.name
	}
	diff := "+ " + what + "\n"
	for _, f := range w.fields {
		body[f.name] = f.value
		wanted, err := plain(f.value)
		if err != nil {
			return none, within(f.arg, err)
		}
		diff += "+ " + f.arg + ": " + show(wanted) + "\n"
	}
	if w.description != nil {
		diff += "+ description: " + *w.description + "\n"
	}
	p := sdk.Plan[objectOut]{Changed: true, Diff: diff, Out: objectOut{Exists: true}}
	if w.parts != nil {
		more, err := w.parts(ctx, nil, false)
		if err != nil {
			return none, within(what, err)
		}
		p.Diff += more
	}
	if !write {
		return p, nil
	}
	o, err := s.create(ctx, k, w, key, body)
	if err != nil {
		return p, within("create "+what, err)
	}
	if err := s.finish(ctx, k, w, o); err != nil {
		return p, within("finish "+what, err)
	}
	if w.parts != nil {
		if _, err := w.parts(ctx, o, true); err != nil {
			return p, within("finish "+what, err)
		}
	}
	return s.result(ctx, k, o, p)
}

// create sends the creation once. If nobody knows what became of it, it looks
// for the object with the key of the call, and never sends it again.
func (s *session) create(ctx context.Context, k kind, w want, key string, body map[string]any) (object, error) {
	a, err := s.do(ctx, http.MethodPost, k.service, k.path, map[string]any{k.one: body}, nil)
	if err == nil {
		var in map[string]object
		if err = decode(a.body, &in); err == nil && k.idOf(in[k.one]) != "" {
			return in[k.one], nil
		}
		err = sdk.Errorf("openstack", "%s: POST %s /%s: the answer has no %s", s.base, k.service, k.path, k.one)
	}
	if c := status(err); c >= 400 && c < 500 || ctx.Err() != nil {
		return nil, err
	}
	if o, lost := s.called(ctx, k, w, key); lost == nil && o != nil {
		return o, nil
	}
	return nil, err
}

// called gives the object that the call with this key has made and not
// finished, and nil if there is none.
func (s *session) called(ctx context.Context, k kind, w want, key string) (object, error) {
	var q url.Values
	if k.byName {
		q = url.Values{"name": {w.name}}
	}
	all, err := s.all(ctx, k, q)
	if err != nil {
		return nil, err
	}
	for _, o := range all {
		if o.text("description") == halfMade+key && s.own(o) {
			return o, nil
		}
	}
	return nil, nil
}

// finish marks a new object as the owner's, and gives it its description.
func (s *session) finish(ctx context.Context, k kind, w want, o object) error {
	if s.in.Owner != "" {
		if _, err := s.do(ctx, http.MethodPut, k.service, k.at(o)+"/tags/"+url.PathEscape(ownerTag+s.in.Owner), nil, nil); err != nil {
			return within("tag it", err)
		}
	}
	description := ""
	switch {
	case k.name == "description":
		description = w.name
	case w.description != nil:
		description = *w.description
	}
	_, err := s.do(ctx, http.MethodPut, k.service, k.at(o), map[string]any{k.one: map[string]any{"description": description}}, nil)
	return err
}

// remove deletes an object. One that is gone meanwhile is as the course asks.
func (s *session) remove(ctx context.Context, k kind, w want, o object) error {
	if w.empty != nil {
		if err := w.empty(ctx, o); err != nil {
			return err
		}
	}
	_, err := s.do(ctx, http.MethodDelete, k.service, k.at(o), nil, nil)
	if status(err) == http.StatusNotFound {
		return nil
	}
	return err
}

// ref gives the ID of an object that another one refers to, by its name or
// ID. In a simulation the course may be about to make it: its name then
// stands for the ID.
func (s *session) ref(ctx context.Context, kind, name string, write bool) (string, error) {
	o, err := s.find(ctx, kind, name)
	switch {
	case err != nil:
		return "", err
	case o != nil:
		return kinds[kind].idOf(o), nil
	case !write:
		return name + " (not made yet)", nil
	}
	return "", sdk.Errorf("not_found", "there is no %s %s", title(kind), name)
}

// plain gives a value as it is after a travel through JSON, to compare it
// with what the API gives.
func plain(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	return out, decode(b, &out)
}

// show writes a value on one line, for a diff.
func show(v any) string {
	switch v := v.(type) {
	case nil:
		return "none"
	case string:
		return v
	}
	b, _ := json.Marshal(v) // it came from JSON
	return string(b)
}

// same says whether have is what is wanted. An object may have more fields
// than wanted, such as the MAC address that Neutron adds to a pair; a list has
// as many elements, in any order unless ordered.
func same(want, have any, ordered bool) bool {
	switch w := want.(type) {
	case map[string]any:
		h, ok := have.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range w {
			if !same(v, h[k], ordered) {
				return false
			}
		}
		return true
	case []any:
		h, ok := have.([]any)
		if !ok || len(w) != len(h) {
			return false
		}
		left := slices.Clone(h)
		for i, v := range w {
			if ordered {
				if !same(v, h[i], ordered) {
					return false
				}
				continue
			}
			j := slices.IndexFunc(left, func(x any) bool { return same(v, x, ordered) })
			if j < 0 {
				return false
			}
			left = slices.Delete(left, j, j+1)
		}
		return true
	}
	return reflect.DeepEqual(want, have)
}
