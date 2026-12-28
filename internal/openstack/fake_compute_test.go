package openstack

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// goTo makes an object show the state now, and after f.slow looks the state
// then; "" is that it is gone.
func (f *fake) goTo(o map[string]any, now, then string) {
	o["status"], o["_then"], o["_looks"] = now, then, f.slow
	if f.slow == 0 {
		o["status"] = then
	}
}

// settle moves on, by one look, the object that a request reads.
func (f *fake) settle(service, path string) {
	collection, id, _ := strings.Cut(path, "/")
	at := service + "/" + collection
	for i, o := range f.objects[at] {
		then, ok := o["_then"].(string)
		if o["id"] != id || !ok {
			continue
		}
		if n := o["_looks"].(int); n > 0 {
			o["_looks"] = n - 1
			return
		}
		delete(o, "_then")
		o["status"] = then
		if then == "" {
			f.objects[at] = slices.Delete(f.objects[at], i, i+1)
		}
		return
	}
}

// createSlow makes a server or a volume.
func (f *fake) createSlow(w http.ResponseWriter, k kind, at string, in map[string]any) {
	id := f.next()
	o := map[string]any{"id": id, "metadata": map[string]any{}}
	maps.Copy(o, in)
	now, then, bad := "creating", "available", "error"
	if k.path == "volumes" {
		o["os-vol-tenant-attr:tenant_id"] = ours
		for field, value := range map[string]any{"description": nil, "volume_type": "lvm", "availability_zone": "nova", "attachments": []any{}} {
			if o[field] == nil {
				o[field] = value
			}
		}
		if ref, ok := in["imageRef"]; ok {
			o["volume_image_metadata"] = map[string]any{"image_id": ref, "image_name": f.nameOf("image/images", ref)}
		}
	} else {
		now, then, bad = "BUILD", "ACTIVE", "ERROR"
		f.plug(o, in)
	}
	if f.fault != "" {
		then = bad
		o["fault"] = map[string]any{"message": f.fault}
	}
	f.goTo(o, now, then)
	f.add(at, o)
	answerWith(w, http.StatusAccepted, map[string]any{k.one: map[string]any{"id": id, "adminPass": "s3cret"}})
}

func (f *fake) nameOf(at string, id any) any {
	for _, o := range f.objects[at] {
		if o["id"] == id {
			return o["name"]
		}
	}
	return nil
}

// plug gives a new server its ports, its addresses and its disks.
func (f *fake) plug(o, in map[string]any) {
	o["tenant_id"], o["flavor"], o["image"] = ours, map[string]any{"id": in["flavorRef"]}, ""
	if ref, ok := in["imageRef"]; ok {
		o["image"] = map[string]any{"id": ref}
	}
	groups := []any{}
	for _, g := range object(in).objects("security_groups") {
		groups = append(groups, g["name"])
	}
	addresses := map[string]any{}
	for i, n := range object(in).objects("networks") {
		if p := n.text("port"); p != "" {
			for _, port := range f.objects["network/ports"] {
				if port["id"] == p {
					port["device_id"] = o["id"]
				}
			}
			continue
		}
		f.add("network/ports", map[string]any{"id": f.next(), "name": "", "project_id": ours, "device_id": o["id"], "network_id": n["uuid"], "security_groups": groups, "fixed_ips": []any{}})
		addresses[fmt.Sprint(f.nameOf("network/networks", n["uuid"]))] = []any{map[string]any{"addr": fmt.Sprintf("10.0.%d.7", i), "OS-EXT-IPS:type": "fixed"}}
	}
	o["addresses"] = addresses
	for i, d := range object(in).objects("block_device_mapping_v2") {
		device := fmt.Sprintf("/dev/vd%c", 'a'+i)
		switch {
		case d.text("source_type") == "volume":
			f.attach(d.text("uuid"), o["id"], device)
		case d.text("destination_type") == "volume":
			f.add("volume/volumes", map[string]any{"id": f.next(), "name": "", "status": "in-use", "size": d["volume_size"], "volume_type": d["volume_type"], "metadata": map[string]any{},
				"attachments": []any{map[string]any{"server_id": o["id"], "device": device}}, "_root": d["delete_on_termination"]})
		}
	}
}

func (f *fake) attach(volume string, server any, device string) {
	for _, v := range f.objects["volume/volumes"] {
		if v["id"] == volume {
			v["attachments"] = []any{map[string]any{"server_id": server, "device": device}}
			f.goTo(v, "attaching", "in-use")
		}
	}
}

// writeSlow carries out what changes a server or a volume.
func (f *fake) writeSlow(w http.ResponseWriter, r *http.Request, k kind, o map[string]any, parts []string, body map[string]any) {
	what := ""
	if len(parts) > 2 {
		what = parts[2]
	}
	bad := func(message string) {
		answerWith(w, http.StatusBadRequest, map[string]any{"badRequest": map[string]any{"message": message}})
	}
	meta, _ := o["metadata"].(map[string]any)
	switch {
	case what == "metadata" && r.Method == http.MethodPost:
		maps.Copy(meta, body["metadata"].(map[string]any))
		answerWith(w, http.StatusOK, map[string]any{"metadata": meta})
	case what == "metadata":
		delete(meta, parts[3])
		w.WriteHeader(http.StatusNoContent)
	case what == "os-volume_attachments" && r.Method == http.MethodPost:
		f.attach(object(body["volumeAttachment"].(map[string]any)).text("volumeId"), o["id"], "/dev/vdx")
		answerWith(w, http.StatusOK, map[string]any{})
	case what == "os-volume_attachments":
		for _, v := range f.objects["volume/volumes"] {
			if v["id"] == parts[3] {
				v["attachments"] = []any{}
				f.goTo(v, "detaching", "available")
			}
		}
		w.WriteHeader(http.StatusAccepted)
	case what == "action":
		f.act(w, r, o, body, bad)
	case r.Method == http.MethodDelete:
		if k.path == "volumes" && len(object(o).objects("attachments")) > 0 {
			bad("Volume status must be available")
			return
		}
		f.objects["network/ports"] = slices.DeleteFunc(f.objects["network/ports"], func(p map[string]any) bool { return p["device_id"] == o["id"] && p["name"] == "" })
		f.objects["volume/volumes"] = slices.DeleteFunc(f.objects["volume/volumes"], func(v map[string]any) bool {
			for _, a := range object(v).objects("attachments") {
				if a["server_id"] == o["id"] {
					v["attachments"], v["status"] = []any{}, "available"
					return v["_root"] == true
				}
			}
			return false
		})
		f.goTo(o, "deleting", "")
		if f.slow == 0 {
			at := k.service + "/" + k.path
			f.objects[at] = slices.DeleteFunc(f.objects[at], func(x map[string]any) bool { return x["id"] == o["id"] })
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		in, _ := body[k.one].(map[string]any)
		maps.Copy(o, in)
		answerWith(w, http.StatusOK, map[string]any{k.one: o})
	}
}

// powerActions are the actions that change whether a server runs: the states
// from which Nova takes them, and what it shows during and after.
var powerActions = map[string]struct {
	from      []string
	now, then string
}{
	"os-start": {[]string{"SHUTOFF"}, "SHUTOFF", "ACTIVE"},
	"os-stop":  {[]string{"ACTIVE"}, "ACTIVE", "SHUTOFF"},
	"reboot":   {[]string{"ACTIVE", "SHUTOFF", "PAUSED"}, "HARD_REBOOT", "ACTIVE"},
	"pause":    {[]string{"ACTIVE"}, "ACTIVE", "PAUSED"},
	"unpause":  {[]string{"PAUSED"}, "PAUSED", "ACTIVE"},
	"shelve":   {[]string{"ACTIVE", "SHUTOFF", "PAUSED"}, "ACTIVE", "SHELVED_OFFLOADED"},
	"unshelve": {[]string{"SHELVED", "SHELVED_OFFLOADED"}, "SHELVED_OFFLOADED", "ACTIVE"},
}

// act carries out an action on a server or a volume.
func (f *fake) act(w http.ResponseWriter, r *http.Request, o, body map[string]any, bad func(string)) {
	if in, ok := body["os-extend"].(map[string]any); ok {
		if o["status"] == "in-use" && r.Header.Get("OpenStack-API-Version") != "volume 3.42" {
			bad("Volume status must be available to extend")
			return
		}
		o["size"] = in["new_size"]
		f.goTo(o, "extending", o["status"].(string))
	}
	for name, c := range powerActions {
		if _, ok := body[name]; !ok {
			continue
		}
		_, busy := o["_then"]
		if have := o["status"].(string); busy && f.slow > 0 || !slices.Contains(c.from, have) {
			bad("Cannot '" + name + "' instance while it is in " + have)
			return
		}
		if in, ok := body[name].(map[string]any); name == "reboot" && (!ok || in["type"] != "HARD") {
			bad("reboot: want the type HARD")
			return
		}
		f.acts = append(f.acts, name)
		f.goTo(o, c.now, c.then)
	}
	if in, ok := body["os-getConsoleOutput"].(map[string]any); ok {
		out := f.console
		if n, ok := in["length"].(float64); ok {
			lines := strings.SplitAfter(strings.TrimSuffix(out, "\n"), "\n")
			out = strings.Join(lines[max(0, len(lines)-int(n)):], "")
		}
		answerWith(w, http.StatusOK, map[string]any{"output": out})
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
