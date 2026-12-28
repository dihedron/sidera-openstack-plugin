package openstack

import (
	"cmp"
	"context"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

// maxUserData is how much user data Nova takes, in bytes of base64.
const maxUserData = 65535

type rootVolumeIn struct {
	Size int    `sidera:"size,required" doc:"its size in GiB"`
	Type string `sidera:"type" doc:"the type of volume that the cloud offers, by name"`
	Keep bool   `sidera:"keep" doc:"keep it when the server is deleted"`
}

type serverIn struct {
	Name           string            `sidera:"name,required" doc:"the name of the server, or the ID of one that is there"`
	State          string            `sidera:"state,enum=running|stopped|absent,default=running" doc:"running, stopped or absent"`
	Image          string            `sidera:"image" doc:"the image, by name or ID; needed to make the server, and only its creation sets it"`
	Flavor         string            `sidera:"flavor" doc:"the flavor, by name or ID; needed to make the server, and only its creation sets it"`
	Networks       []string          `sidera:"networks" doc:"the networks that it gets a new port on, by name or ID, in this order; only its creation sets them"`
	Ports          []string          `sidera:"ports" doc:"ports made before that it takes, by name or ID, after networks; only its creation sets them"`
	SecurityGroups []string          `sidera:"security_groups" doc:"the security groups of its ports, by name or ID: all of them; those in ports keep their own; unset keeps those there are, and a new server gets the group default"`
	KeyPair        string            `sidera:"key_pair" doc:"the key pair that the image lets in; counts only at its creation"`
	Volumes        []string          `sidera:"volumes" doc:"the volumes attached to it, by name or ID: all of them, but the one it starts from; unset keeps those there are"`
	UserData       string            `sidera:"user_data" doc:"what cloud-init reads at the first start; no secret goes here, as every process of the server can read it at any time; counts only at its creation"`
	Metadata       map[string]string `sidera:"metadata" doc:"its metadata: all of it, but the keys of the plugin; unset keeps what there is"`
	RootVolume     *rootVolumeIn     `sidera:"root_volume" doc:"start from a new volume with the image on it, such as {\"size\": 20}; counts only at its creation"`
	Zone           string            `sidera:"zone" doc:"the availability zone; counts only at its creation"`
	ServerGroup    string            `sidera:"server_group" doc:"the server group, by name or ID; counts only at its creation"`
	Wait           string            `sidera:"wait,enum=active|ssh_keys,default=active" doc:"when a new server is ready: active, or ssh_keys, once its host keys are known"`
}

type serverOut struct {
	Exists    bool                `sidera:"exists" doc:"the server is there"`
	ID        string              `sidera:"id,known_after_apply" doc:"its ID"`
	Address   string              `sidera:"address,known_after_apply" doc:"its first floating IP, else its first fixed address, IPv4 before IPv6"`
	Addresses map[string][]string `sidera:"addresses,known_after_apply" doc:"its addresses by network"`
	HostKeys  string              `sidera:"host_keys,known_after_apply" doc:"its public host keys, one a line, once wait = \"ssh_keys\" has read them"`
	JSON      string              `sidera:"json,known_after_apply" doc:"the server as OpenStack gives it, for json.decode"`
}

// serverOf is a server as the operation gives it back.
func serverOf(o object) (serverOut, error) {
	plain, err := kinds["server"].out(o)
	out := serverOut{Exists: plain.Exists, ID: plain.ID, JSON: plain.JSON, Addresses: map[string][]string{}}
	nets, _ := o["addresses"].(map[string]any)
	for net := range nets {
		for _, a := range object(nets).objects(net) {
			out.Addresses[net] = append(out.Addresses[net], a.text("addr"))
		}
	}
	out.Address = cmp.Or(o.address("floating", ""), o.address("fixed", ""))
	out.HostKeys = o.hostKeys()
	return out, err
}

// address is the first address of a server that is floating or fixed, on a
// network or, for "", on any: IPv4 before IPv6, and in the order of the names
// of the networks. It is "" if there is none.
func (o object) address(typ, network string) string {
	nets, _ := o["addresses"].(map[string]any)
	v6 := ""
	for _, net := range slices.Sorted(maps.Keys(nets)) {
		if network != "" && net != network {
			continue
		}
		for _, a := range object(nets).objects(net) {
			ip, err := netip.ParseAddr(a.text("addr"))
			switch {
			case err != nil || a.text("OS-EXT-IPS:type") != typ:
			case ip.Is4():
				return a.text("addr")
			case v6 == "":
				v6 = a.text("addr")
			}
		}
	}
	return v6
}

// hostKeys are the public host keys that the plugin keeps in the metadata of
// a server, one a line.
func (o object) hostKeys() string {
	var keys []string
	meta := o.metadata()
	for _, k := range slices.Sorted(maps.Keys(meta)) {
		if strings.HasPrefix(k, metaHostKey) {
			keys = append(keys, meta[k])
		}
	}
	return strings.Join(keys, "\n")
}

func server(ctx sdk.Ctx, s *session, in serverIn, write bool) (sdk.Plan[serverOut], error) {
	none := sdk.Plan[serverOut]{}
	what := "server " + in.Name
	for key, v := range in.Metadata {
		switch {
		case reserved(key):
			return none, sdk.Errorf("invalid_argument", "metadata: %s is the plugin's", key)
		case len(v) > 255:
			return none, sdk.Errorf("invalid_argument", "metadata: %s is longer than 255 characters", key)
		}
	}
	o, err := s.find(ctx, "server", in.Name)
	switch {
	case err != nil:
		return none, err
	case o == nil && in.State == "absent":
		return none, nil
	case in.State == "absent":
		return s.removeServer(ctx, o, what, write)
	}
	p := sdk.Plan[serverOut]{Changed: true, Out: serverOut{Exists: true}}
	id, key := "", ctx.Key()
	made := o != nil && key != "" && o.metadata()[metaKey] == key // by this call, before the run was cut short
	if o == nil {
		body, diff, err := s.newServer(ctx, in, write)
		if err != nil {
			return none, err
		}
		p.Diff = "+ " + what + "\n" + diff
		if !write {
			return p, nil
		}
		body["server"].(map[string]any)["metadata"] = merged(in.Metadata, s.marks(key))
		var header map[string]string
		if in.RootVolume != nil && in.RootVolume.Type != "" { // from this version of its API on, Nova makes a volume of a type
			header = map[string]string{"X-OpenStack-Nova-API-Version": "2.67"}
		}
		if id, err = s.post(ctx, kinds["server"], in.Name, key, body, header); err != nil {
			return p, within("create "+what, err)
		}
		made = true
	} else {
		id = o.text("id")
	}
	if write && (made || o.text("status") == "BUILD") {
		if o, err = s.serverIs(ctx, id, "ACTIVE", "SHUTOFF"); err != nil {
			return p, within(what, err)
		}
	}
	if err := broken(what, o); err != nil {
		return none, err
	}
	if in.Wait == "ssh_keys" {
		switch out, _ := serverOf(o); {
		case out.HostKeys != "":
		case !made:
			return none, sdk.Errorf("precondition", "%s: its host keys are not known. They are read from the console only by the call that makes the server: later, whoever is root there can print any. Delete it to make it anew, or leave wait out and supply the keys", what)
		default:
			if err := s.learnKeys(ctx, id); err != nil {
				return p, within(what, err)
			}
		}
	}
	due, err := s.serverSteps(ctx, in, o, what, write)
	if err != nil {
		return none, err
	}
	if len(due) == 0 && !made {
		out, err := serverOf(o)
		return sdk.Plan[serverOut]{Out: out}, err
	}
	if err := s.owns(what, o); err != nil {
		return none, err
	}
	if p.Diff == "" && len(due) > 0 {
		p.Diff = "~ " + what + "\n" + due.diff()
	}
	if !write {
		return p, nil
	}
	if err := due.do(ctx); err != nil {
		return p, within("change "+what, err)
	}
	if o, err = s.read(ctx, kinds["server"], id); err != nil {
		return p, err
	}
	p.Out, err = serverOf(o)
	return p, err
}

// newServer is the body of the creation, without the metadata, and what of it
// a person reads.
func (s *session) newServer(ctx context.Context, in serverIn, write bool) (map[string]any, string, error) {
	fail := func(kind, format string, args ...any) (map[string]any, string, error) {
		return nil, "", sdk.Errorf(kind, format, args...)
	}
	data := base64.StdEncoding.EncodeToString([]byte(in.UserData))
	switch {
	case uuid.MatchString(in.Name):
		return fail("not_found", "there is no server with the ID %s: to make one, give a name", in.Name)
	case in.Image == "" || in.Flavor == "":
		return fail("invalid_argument", "server %s does not exist, and to make it image and flavor are needed", in.Name)
	case len(data) > maxUserData:
		return fail("invalid_argument", "user_data is too long: OpenStack takes about 48 KiB")
	case in.RootVolume != nil && in.RootVolume.Size < 1:
		return fail("invalid_argument", "root_volume: size %d: want a number of GiB", in.RootVolume.Size)
	}
	var err error
	// ref adds a line to the difference, and gives the ID
	diff := ""
	ref := func(arg, kind, name string) string {
		if err != nil {
			return ""
		}
		var id string
		id, err = s.ref(ctx, kind, name, write)
		diff += "+ " + arg + ": " + name + "\n"
		return id
	}
	image := ref("image", "image", in.Image)
	srv := map[string]any{"name": in.Name, "flavorRef": ref("flavor", "flavor", in.Flavor)}
	var nics []map[string]string
	for _, n := range in.Networks {
		nics = append(nics, map[string]string{"uuid": ref("network", "network", n)})
	}
	for _, p := range in.Ports {
		nics = append(nics, map[string]string{"port": ref("port", "port", p)})
	}
	if nics != nil {
		srv["networks"] = nics
	}
	if in.SecurityGroups != nil {
		groups := []map[string]string{}
		for _, g := range in.SecurityGroups {
			groups = append(groups, map[string]string{"name": ref("security_group", "security_group", g)}) // Nova takes an ID here too
		}
		srv["security_groups"] = groups
	}
	disk := map[string]any{"boot_index": 0, "uuid": image, "source_type": "image", "destination_type": "local", "delete_on_termination": true}
	if v := in.RootVolume; v != nil {
		disk["destination_type"], disk["volume_size"], disk["delete_on_termination"] = "volume", v.Size, !v.Keep
		diff += fmt.Sprintf("+ root_volume: %d GiB\n", v.Size)
		if v.Type != "" {
			disk["volume_type"] = v.Type
			diff += "+ root_volume type: " + v.Type + "\n"
			if nics == nil { // the version of the API that knows the type wants this written out
				srv["networks"] = "auto"
			}
		}
	} else {
		srv["imageRef"] = image
	}
	disks := []map[string]any{disk}
	for _, v := range in.Volumes {
		disks = append(disks, map[string]any{"boot_index": -1, "uuid": ref("volume", "volume", v), "source_type": "volume", "destination_type": "volume", "delete_on_termination": false})
	}
	if in.RootVolume != nil || len(in.Volumes) > 0 {
		srv["block_device_mapping_v2"] = disks
	}
	if in.KeyPair != "" {
		srv["key_name"] = in.KeyPair
		diff += "+ key_pair: " + in.KeyPair + "\n"
	}
	if in.UserData != "" {
		srv["user_data"] = data
		diff += fmt.Sprintf("+ user_data: %d bytes\n", len(in.UserData))
	}
	if in.Zone != "" {
		srv["availability_zone"] = in.Zone
		diff += "+ zone: " + in.Zone + "\n"
	}
	for _, k := range slices.Sorted(maps.Keys(in.Metadata)) {
		diff += "+ metadata." + k + ": " + in.Metadata[k] + "\n"
	}
	body := map[string]any{"server": srv}
	if in.ServerGroup != "" {
		body["os:scheduler_hints"] = map[string]any{"group": ref("server_group", "server_group", in.ServerGroup)}
	}
	if in.State == "stopped" {
		diff += "+ state: stopped\n"
	}
	return body, diff, err
}

// broken is an error for a server in a state from which this plugin cannot
// bring it to the one that the course asks.
func broken(what string, o object) error {
	switch st := o.text("status"); st {
	case "ACTIVE", "SHUTOFF", "BUILD":
		return nil
	case "ERROR":
		fault, _ := o["fault"].(map[string]any)
		return sdk.Errorf("openstack", "%s (ID %s) is in the state ERROR: %s", what, o.text("id"), clean(object(fault).text("message")))
	default:
		return sdk.Errorf("precondition", "%s is in the state %s, and the plugin knows ACTIVE and SHUTOFF: somebody else is at work on it", what, st)
	}
}

// serverIs waits until a server is in one of the states, and gives it. One
// that goes to ERROR ends the wait, and stays there to be looked at.
func (s *session) serverIs(ctx context.Context, id string, states ...string) (object, error) {
	var o object
	err := s.until(ctx, "the server to be "+states[0], func() (bool, error) {
		var err error
		if o, err = s.read(ctx, kinds["server"], id); err != nil {
			return false, err
		}
		if o == nil {
			return false, sdk.Errorf("concurrent_modification", "somebody deleted the server meanwhile")
		}
		if o.text("status") == "ERROR" {
			return false, broken("the server", o)
		}
		// between two states the old one still shows, with a task beside it
		return slices.Contains(states, o.text("status")) && o.text("OS-EXT-STS:task_state") == "", nil
	})
	return o, err
}

// named says whether an ID is that of the object that a course calls ref. The
// object with this ID is asked for its name, and not the name for its ID: an
// image that is published again under its old name is another one, and the
// servers made from the old one are still right. An object that is gone
// cannot tell, and is taken as the right one.
func (s *session) named(ctx context.Context, kind, id, ref string) (string, bool, error) {
	if id == ref {
		return id, true, nil
	}
	o, err := s.read(ctx, kinds[kind], id)
	if err != nil || o == nil {
		return id, true, err
	}
	return kinds[kind].nameOf(o), kinds[kind].nameOf(o) == ref, nil
}

// serverSteps are the changes that bring a server to what the course asks. A
// difference in what only the creation sets is an error.
func (s *session) serverSteps(ctx context.Context, in serverIn, o object, what string, write bool) (steps, error) {
	id := o.text("id")
	fixed := func(arg, have, want string) error {
		return sdk.Errorf("precondition", "%s: %s is %s, not %s, and only its creation sets it: delete it first to make it anew", what, arg, have, want)
	}
	for _, c := range []struct{ kind, ref string }{{"image", in.Image}, {"flavor", in.Flavor}} {
		of, _ := o[c.kind].(map[string]any)
		have := object(of).text("id")
		if c.ref == "" || have == "" { // a server that starts from a volume has no image
			continue
		}
		name, ok, err := s.named(ctx, c.kind, have, c.ref)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fixed(c.kind, name, c.ref)
		}
	}

	var due steps
	if in.Networks != nil || in.Ports != nil || in.SecurityGroups != nil {
		more, err := s.portSteps(ctx, in, id, fixed, write)
		if err != nil {
			return nil, err
		}
		due = append(due, more...)
	}
	if in.Volumes != nil {
		more, err := s.attachSteps(ctx, in.Volumes, o, write)
		if err != nil {
			return nil, err
		}
		due = append(due, more...)
	}
	if in.Metadata != nil {
		due = append(due, s.metadataSteps(in.Metadata, o)...)
	}
	want, action := "ACTIVE", "os-start"
	if in.State == "stopped" {
		want, action = "SHUTOFF", "os-stop"
	}
	if have := o.text("status"); have != want && have != "BUILD" {
		due = append(due, step{
			diff: "- status: " + have + "\n+ status: " + want + "\n",
			do: func(ctx context.Context) error {
				if _, err := s.action(ctx, kinds["server"], id, action, nil, nil); err != nil {
					return err
				}
				_, err := s.serverIs(ctx, id, want)
				return err
			},
		})
	}
	return due, nil
}

// portSteps compares the ports of a server with the networks and the ports
// that the course gives, and changes their security groups.
func (s *session) portSteps(ctx context.Context, in serverIn, id string, fixed func(arg, have, want string) error, write bool) (steps, error) {
	ports, err := s.all(ctx, kinds["port"], url.Values{"device_id": {id}})
	if err != nil {
		return nil, err
	}
	var given []string // the IDs of ports
	for _, p := range in.Ports {
		pid, err := s.ref(ctx, "port", p, write)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(ports, func(o object) bool { return o.text("id") == pid }) {
			return nil, fixed("ports", "without "+p, "with it")
		}
		given = append(given, pid)
	}
	own := slices.DeleteFunc(ports, func(o object) bool { return slices.Contains(given, o.text("id")) })
	if in.Networks != nil {
		var have, want []string
		for _, p := range own {
			have = append(have, p.text("network_id"))
		}
		for _, n := range in.Networks {
			nid, err := s.ref(ctx, "network", n, write)
			if err != nil {
				return nil, err
			}
			want = append(want, nid)
		}
		slices.Sort(have)
		slices.Sort(want)
		if !slices.Equal(have, want) {
			return nil, fixed("networks", strings.Join(have, ", "), strings.Join(want, ", "))
		}
	}
	if in.SecurityGroups == nil {
		return nil, nil
	}
	groups := []any{} // IDs, as same wants them
	for _, g := range in.SecurityGroups {
		gid, err := s.ref(ctx, "security_group", g, write)
		if err != nil {
			return nil, err
		}
		groups = append(groups, gid)
	}
	var due steps
	for _, p := range own {
		if same(groups, p["security_groups"], false) {
			continue
		}
		due = append(due, step{
			diff: "- security_groups: " + show(p["security_groups"]) + "\n+ security_groups: " + show(groups) + "\n",
			do: func(ctx context.Context) error {
				return s.put(ctx, kinds["port"].at(p), map[string]any{"port": map[string]any{"security_groups": groups}})
			},
		})
	}
	return due, nil
}

// firstDisk is the name of the disk that a server starts from.
var firstDisk = regexp.MustCompile(`^/dev/[a-z]*a$`)

// attachSteps attaches the volumes that the course gives, and detaches the
// others, but never the one that the server starts from.
func (s *session) attachSteps(ctx context.Context, volumes []string, o object, write bool) (steps, error) {
	path := kinds["server"].at(o) + "/os-volume_attachments"
	var list struct {
		Attached []object `json:"volumeAttachments"`
	}
	if err := s.get(ctx, "compute", path, &list); err != nil {
		return nil, err
	}
	var have []string
	fromVolume := o.text("image") == ""
	for _, a := range list.Attached {
		if fromVolume && firstDisk.MatchString(a.text("device")) {
			continue
		}
		have = append(have, a.text("volumeId"))
	}
	var due steps
	var want []string
	for _, v := range volumes {
		id, err := s.ref(ctx, "volume", v, write)
		if err != nil {
			return nil, err
		}
		want = append(want, id)
		if slices.Contains(have, id) {
			continue
		}
		due = append(due, step{diff: "+ volume: " + v + "\n", do: func(ctx context.Context) error {
			if _, err := s.do(ctx, http.MethodPost, "compute", path, map[string]any{"volumeAttachment": map[string]any{"volumeId": id}}, nil); err != nil {
				return within("attach volume "+v, err)
			}
			_, err := s.volumeIs(ctx, id, "in-use")
			return within("attach volume "+v, err)
		}})
	}
	for _, id := range have {
		if slices.Contains(want, id) {
			continue
		}
		due = append(due, step{diff: "- volume: " + id + "\n", do: func(ctx context.Context) error {
			if _, err := s.do(ctx, http.MethodDelete, "compute", path+"/"+id, nil, nil); err != nil {
				return within("detach volume "+id, err)
			}
			_, err := s.volumeIs(ctx, id, "available")
			return within("detach volume "+id, err)
		}})
	}
	return due, nil
}

// metadataSteps sets the keys that the course gives, and removes the others,
// but never those of the plugin.
func (s *session) metadataSteps(want map[string]string, o object) steps {
	path := kinds["server"].at(o) + "/metadata"
	have := o.metadata()
	set, diff := map[string]string{}, ""
	for _, k := range slices.Sorted(maps.Keys(want)) {
		old, ok := have[k]
		if ok && old == want[k] {
			continue
		}
		if ok {
			diff += "- metadata." + k + ": " + old + "\n"
		}
		set[k] = want[k]
		diff += "+ metadata." + k + ": " + want[k] + "\n"
	}
	var due steps
	if len(set) > 0 {
		due = append(due, step{diff: diff, do: func(ctx context.Context) error { return s.setMetadata(ctx, path, set) }})
	}
	for _, k := range slices.Sorted(maps.Keys(have)) {
		if _, ok := want[k]; ok || reserved(k) {
			continue
		}
		due = append(due, step{diff: "- metadata." + k + ": " + have[k] + "\n", do: func(ctx context.Context) error {
			_, err := s.do(ctx, http.MethodDelete, "compute", path+"/"+url.PathEscape(k), nil, nil)
			if status(err) == http.StatusNotFound {
				return nil
			}
			return err
		}})
	}
	return due
}

// setMetadata sets keys of the metadata at path, and leaves the others.
func (s *session) setMetadata(ctx context.Context, path string, set map[string]string) error {
	_, err := s.do(ctx, http.MethodPost, "compute", path, map[string]any{"metadata": set}, nil)
	return err
}

// removeServer deletes a server and waits until it is gone, so that the next
// operation can delete what it used. Its volumes stay, but the one it started
// from, unless the course said to keep it.
func (s *session) removeServer(ctx context.Context, o object, what string, write bool) (sdk.Plan[serverOut], error) {
	if err := s.owns(what, o); err != nil {
		return sdk.Plan[serverOut]{}, err
	}
	p := sdk.Plan[serverOut]{Changed: true, Diff: "- " + what + "\n"}
	if !write {
		return p, nil
	}
	k := kinds["server"]
	if _, err := s.do(ctx, http.MethodDelete, k.service, k.at(o), nil, nil); err != nil && status(err) != http.StatusNotFound {
		return p, within("delete "+what, err)
	}
	return p, within("delete "+what, s.until(ctx, "the server to go", func() (bool, error) {
		left, err := s.read(ctx, k, k.idOf(o))
		if left.text("status") == "ERROR" && o.text("status") != "ERROR" {
			return false, broken("the server", left)
		}
		return left == nil || left.gone(), err
	}))
}
