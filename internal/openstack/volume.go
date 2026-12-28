package openstack

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type volumeIn struct {
	Name        string  `sidera:"name,required" doc:"the name of the volume, or the ID of one that is there"`
	State       string  `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	Description *string `sidera:"description" doc:"the description; unset keeps the one there is"`
	Size        int     `sidera:"size" doc:"the size in GiB; needed to make the volume; it can grow, also while a server uses it, and never shrinks"`
	Type        string  `sidera:"type" doc:"the type of volume that the cloud offers, by name; only the creation sets it"`
	Image       string  `sidera:"image" doc:"the image to fill it with, by name or ID; only the creation sets it"`
	Zone        string  `sidera:"zone" doc:"the availability zone; only the creation sets it"`
}

func volume(ctx sdk.Ctx, s *session, in volumeIn, write bool) (sdk.Plan[objectOut], error) {
	none := sdk.Plan[objectOut]{}
	k, what := kinds["volume"], "volume "+in.Name
	if in.Size < 0 {
		return none, sdk.Errorf("invalid_argument", "size %d: want a number of GiB", in.Size)
	}
	o, err := s.find(ctx, "volume", in.Name)
	switch {
	case err != nil:
		return none, err
	case o == nil && in.State == "absent":
		return none, nil
	case in.State == "absent":
		return s.removeVolume(ctx, o, what, write)
	}
	p := sdk.Plan[objectOut]{Changed: true, Out: objectOut{Exists: true}}
	if o == nil {
		body, diff, err := s.newVolume(ctx, in, write)
		if err != nil {
			return none, err
		}
		p.Diff = "+ " + what + "\n" + diff
		if !write {
			return p, nil
		}
		body["metadata"] = s.marks(ctx.Key())
		id, err := s.post(ctx, k, in.Name, ctx.Key(), map[string]any{"volume": body}, nil)
		if err != nil {
			return p, within("create "+what, err)
		}
		if o, err = s.volumeIs(ctx, id, "available"); err != nil {
			return p, within("create "+what, err)
		}
		p.Out, err = k.out(o)
		return p, err
	}
	mine := ctx.Key() != "" && o.metadata()[metaKey] == ctx.Key() // this call made it, before the run was cut short
	if write && o.text("status") == "creating" {
		if o, err = s.volumeIs(ctx, k.idOf(o), "available"); err != nil {
			return none, within(what, err)
		}
	}
	due, err := s.volumeSteps(ctx, in, o, what)
	if err != nil {
		return none, err
	}
	if len(due) == 0 {
		p.Changed = mine
		p.Out, err = k.out(o)
		return p, err
	}
	if err := s.owns(what, o); err != nil {
		return none, err
	}
	p.Diff = "~ " + what + "\n" + due.diff()
	if !write {
		return p, nil
	}
	if err := due.do(ctx); err != nil {
		return p, within("change "+what, err)
	}
	return s.result(ctx, k, o, p)
}

// newVolume is the body of the creation, without the marks, and what of it a
// person reads.
func (s *session) newVolume(ctx context.Context, in volumeIn, write bool) (map[string]any, string, error) {
	if uuid.MatchString(in.Name) {
		return nil, "", sdk.Errorf("not_found", "there is no volume with the ID %s: to make one, give a name", in.Name)
	}
	if in.Size == 0 {
		return nil, "", sdk.Errorf("invalid_argument", "volume %s does not exist, and to make it size is needed", in.Name)
	}
	body := map[string]any{"name": in.Name, "size": in.Size}
	diff := fmt.Sprintf("+ size: %d\n", in.Size)
	if in.Description != nil {
		body["description"] = *in.Description
		diff += "+ description: " + *in.Description + "\n"
	}
	if in.Type != "" {
		body["volume_type"] = in.Type
		diff += "+ type: " + in.Type + "\n"
	}
	if in.Image != "" {
		id, err := s.ref(ctx, "image", in.Image, write)
		if err != nil {
			return nil, "", err
		}
		body["imageRef"] = id
		diff += "+ image: " + in.Image + "\n"
	}
	if in.Zone != "" {
		body["availability_zone"] = in.Zone
		diff += "+ zone: " + in.Zone + "\n"
	}
	return body, diff, nil
}

// volumeSteps are the changes that bring a volume to what the course asks. A
// difference that cannot be changed is an error.
func (s *session) volumeSteps(ctx context.Context, in volumeIn, o object, what string) (steps, error) {
	fixed := func(arg, have, want string) error {
		return sdk.Errorf("precondition", "%s: %s is %s, not %s, and only its creation sets it: delete it first to make it anew", what, arg, have, want)
	}
	if st := o.text("status"); strings.HasPrefix(st, "error") {
		return nil, sdk.Errorf("openstack", "%s is in the state %s: look at it, and delete it to make it anew", what, st)
	}
	if have := o.text("volume_type"); in.Type != "" && have != in.Type {
		return nil, fixed("type", have, in.Type)
	}
	if have := o.text("availability_zone"); in.Zone != "" && have != in.Zone {
		return nil, fixed("zone", have, in.Zone)
	}
	if in.Image != "" {
		from, _ := o["volume_image_metadata"].(map[string]any)
		have := object(from)
		if have == nil {
			return nil, fixed("image", "none", in.Image)
		}
		// the name that the image had then: the one that has it now may be a newer one
		if have.text("image_id") != in.Image && have.text("image_name") != in.Image {
			return nil, fixed("image", have.text("image_name"), in.Image)
		}
	}
	var due steps
	k := kinds["volume"]
	if in.Description != nil && o.text("description") != *in.Description {
		due = append(due, step{
			diff: "- description: " + o.text("description") + "\n+ description: " + *in.Description + "\n",
			do: func(ctx context.Context) error {
				_, err := s.do(ctx, http.MethodPut, k.service, k.at(o), map[string]any{"volume": map[string]any{"description": *in.Description}}, nil)
				return err
			},
		})
	}
	have, err := strconv.Atoi(o.text("size"))
	if err != nil {
		return nil, sdk.Errorf("openstack", "%s: the cloud gives no size for it", what)
	}
	switch {
	case in.Size == 0 || in.Size == have:
	case in.Size < have:
		return nil, sdk.Errorf("precondition", "%s has %d GiB, and a volume cannot shrink to %d", what, have, in.Size)
	default:
		due = append(due, step{
			diff: fmt.Sprintf("- size: %d\n+ size: %d\n", have, in.Size),
			do: func(ctx context.Context) error {
				state := o.text("status")
				var header map[string]string
				if state == "in-use" { // Cinder extends a volume in use from this version of its API on
					header = map[string]string{"OpenStack-API-Version": "volume 3.42"}
				}
				if _, err := s.action(ctx, k, k.idOf(o), "os-extend", map[string]any{"new_size": in.Size}, header); err != nil {
					return err
				}
				_, err := s.volumeIs(ctx, k.idOf(o), state)
				return err
			},
		})
	}
	return due, nil
}

// volumeIs waits until a volume is in a state, and gives it. The states that
// start with error end the wait.
func (s *session) volumeIs(ctx context.Context, id, state string) (object, error) {
	var o object
	err := s.until(ctx, "the volume to be "+state, func() (bool, error) {
		var err error
		if o, err = s.read(ctx, kinds["volume"], id); err != nil {
			return false, err
		}
		if o == nil {
			return false, sdk.Errorf("concurrent_modification", "somebody deleted the volume meanwhile")
		}
		if st := o.text("status"); strings.HasPrefix(st, "error") {
			return false, sdk.Errorf("openstack", "the volume (ID %s) went to the state %s", id, st)
		}
		return o.text("status") == state, nil
	})
	return o, err
}

// removeVolume deletes a volume and waits until it is gone.
func (s *session) removeVolume(ctx context.Context, o object, what string, write bool) (sdk.Plan[objectOut], error) {
	none := sdk.Plan[objectOut]{}
	if err := s.owns(what, o); err != nil {
		return none, err
	}
	for _, a := range o.objects("attachments") {
		return none, sdk.Errorf("precondition", "%s is in use by the server with the ID %s", what, a.text("server_id"))
	}
	p := sdk.Plan[objectOut]{Changed: true, Diff: "- " + what + "\n"}
	if !write {
		return p, nil
	}
	k := kinds["volume"]
	if _, err := s.do(ctx, http.MethodDelete, k.service, k.at(o), nil, nil); err != nil && status(err) != http.StatusNotFound {
		return p, within("delete "+what, err)
	}
	return p, within("delete "+what, s.until(ctx, "the volume to go", func() (bool, error) {
		left, err := s.read(ctx, k, k.idOf(o))
		if left != nil && strings.HasPrefix(left.text("status"), "error") {
			return false, sdk.Errorf("openstack", "it went to the state %s", left.text("status"))
		}
		return left == nil, err
	}))
}

type serverGroupIn struct {
	Name   string `sidera:"name,required" doc:"the name of the server group, or the ID of one that is there"`
	State  string `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	Policy string `sidera:"policy,enum=affinity|anti-affinity|soft-affinity|soft-anti-affinity" doc:"affinity keeps its servers on one host, anti-affinity on different ones, and soft- as far as possible; needed to make it, and only its creation sets it"`
}

// serverGroup keeps a server group. Nova has no mark for one: it is deleted
// only when no server is in it.
func serverGroup(ctx sdk.Ctx, s *session, in serverGroupIn, write bool) (sdk.Plan[objectOut], error) {
	none := sdk.Plan[objectOut]{}
	k, what := kinds["server_group"], "server group "+in.Name
	o, err := s.find(ctx, "server_group", in.Name)
	switch {
	case err != nil:
		return none, err
	case o == nil && in.State == "absent":
		return none, nil
	case in.State == "absent":
		if members, _ := o["members"].([]any); len(members) > 0 {
			return none, sdk.Errorf("precondition", "%s has %d servers", what, len(members))
		}
		p := sdk.Plan[objectOut]{Changed: true, Diff: "- " + what + "\n"}
		if write {
			if _, err := s.do(ctx, http.MethodDelete, k.service, k.at(o), nil, nil); err != nil && status(err) != http.StatusNotFound {
				return p, within("delete "+what, err)
			}
		}
		return p, nil
	case o != nil:
		if policies, _ := o["policies"].([]any); in.Policy != "" && !same([]any{in.Policy}, policies, true) {
			return none, sdk.Errorf("precondition", "%s: policy is %s, not %s, and only its creation sets it: delete it first to make it anew", what, show(o["policies"]), in.Policy)
		}
		out, err := k.out(o)
		return sdk.Plan[objectOut]{Out: out}, err
	case uuid.MatchString(in.Name):
		return none, sdk.Errorf("not_found", "there is no server group with the ID %s: to make one, give a name", in.Name)
	case in.Policy == "":
		return none, sdk.Errorf("invalid_argument", "%s does not exist, and to make it policy is needed", what)
	}
	p := sdk.Plan[objectOut]{Changed: true, Diff: "+ " + what + "\n+ policy: " + in.Policy + "\n", Out: objectOut{Exists: true}}
	if !write {
		return p, nil
	}
	_, err = s.do(ctx, http.MethodPost, k.service, k.path, map[string]any{k.one: map[string]any{"name": in.Name, "policies": []string{in.Policy}}}, nil)
	// there was none of this name just before: one that is there now is this one,
	// whether or not the answer came
	if made, lost := s.find(ctx, "server_group", in.Name); lost == nil && made != nil {
		p.Out, err = k.out(made)
		return p, err
	} else if err == nil {
		err = lost
	}
	if err == nil {
		err = sdk.Errorf("concurrent_modification", "somebody deleted it meanwhile")
	}
	return p, within("create "+what, err)
}

// merged is a with the keys of b.
func merged(a, b map[string]string) map[string]string {
	out := map[string]string{}
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}
