package openstack

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// write carries out the requests that change something, with the rules of the
// real services on which the plugin relies. What the rules are was seen on a
// DevStack (make lab).
func (f *fake) write(w http.ResponseWriter, r *http.Request, service, rest string) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	parts := strings.Split(rest, "/")
	if parts[0] == "security-group-rules" {
		f.writeRule(w, r, parts, body)
		return
	}
	for _, k := range kinds {
		if k.service != service || k.path != parts[0] {
			continue
		}
		at := service + "/" + k.path
		if r.Method == http.MethodPost && len(parts) == 1 {
			in, _ := body[k.one].(map[string]any)
			if hints, ok := body["os:scheduler_hints"].(map[string]any); ok {
				in["group"] = hints["group"]
			}
			f.create(w, k, at, in)
			return
		}
		i := slices.IndexFunc(f.objects[at], func(o map[string]any) bool { return k.idOf(o) == parts[1] })
		if i < 0 {
			refuse(w, http.StatusNotFound, "NotFound", "not there")
			return
		}
		o := f.objects[at][i]
		if service != "network" && k.path != "os-keypairs" && k.path != "os-server-groups" {
			f.writeSlow(w, r, k, o, parts, body)
			return
		}
		switch {
		case r.Method == http.MethodDelete:
			f.delete(w, k, at, i)
		case len(parts) == 4 && parts[2] == "tags":
			tags, _ := o["tags"].([]any)
			o["tags"] = append(tags, parts[3])
			w.WriteHeader(http.StatusCreated)
		case len(parts) == 3 && strings.HasSuffix(parts[2], "_router_interface"):
			f.joinRouter(w, o, parts[2], body["subnet_id"])
		default:
			in, _ := body[k.one].(map[string]any)
			f.update(w, r, k, o, in)
		}
		return
	}
	refuse(w, http.StatusNotFound, "NotFound", "no such path")
}

// refuse is a refusal as Neutron writes it.
func refuse(w http.ResponseWriter, status int, typ, message string) {
	answerWith(w, status, map[string]any{"NeutronError": map[string]any{"type": typ, "message": message, "detail": ""}})
}

// next is a new ID.
func (f *fake) next() string {
	f.ids++
	return fmt.Sprintf("%032x", f.ids)
}

func (f *fake) create(w http.ResponseWriter, k kind, at string, in map[string]any) {
	if k.path == "os-keypairs" {
		if slices.ContainsFunc(f.objects[at], func(o map[string]any) bool { return o["name"] == in["name"] }) {
			answerWith(w, http.StatusConflict, map[string]any{"conflictingRequest": map[string]any{"message": "Key pair already exists"}})
			return
		}
		f.add(at, in)
		answerWith(w, http.StatusOK, map[string]any{k.one: in})
		return
	}
	if _, ok := in["routes"]; ok {
		refuse(w, http.StatusBadRequest, "HTTPBadRequest", "Attribute 'routes' not allowed in POST")
		return
	}
	switch k.path {
	case "servers", "volumes":
		f.createSlow(w, k, at, in)
		return
	case "os-server-groups":
		in["id"], in["members"] = f.next(), []any{}
		f.add(at, in)
		answerWith(w, http.StatusOK, map[string]any{k.one: in})
		return
	}
	id := f.next()
	o := map[string]any{"id": id, "project_id": ours, "tenant_id": ours, "revision_number": 1.0, "tags": []any{}, "description": ""}
	switch k.path {
	case "networks":
		maps.Copy(o, map[string]any{"mtu": 1442.0, "port_security_enabled": true, "router:external": false, "shared": false})
	case "subnets":
		maps.Copy(o, map[string]any{"gateway_ip": "10.0.0.1", "enable_dhcp": true, "dns_nameservers": []any{}, "host_routes": []any{}, "allocation_pools": []any{map[string]any{"start": "10.0.0.2", "end": "10.0.0.254"}}})
	case "routers":
		maps.Copy(o, map[string]any{"external_gateway_info": nil, "routes": []any{}})
	case "security-groups":
		o["security_group_rules"] = []any{
			map[string]any{"id": f.next(), "direction": "egress", "ethertype": "IPv4", "protocol": nil, "port_range_min": nil, "remote_ip_prefix": nil},
			map[string]any{"id": f.next(), "direction": "egress", "ethertype": "IPv6", "protocol": nil, "port_range_min": nil, "remote_ip_prefix": nil},
		}
	case "ports":
		maps.Copy(o, map[string]any{"device_id": "", "device_owner": "", "security_groups": []any{"default"}, "allowed_address_pairs": []any{}, "fixed_ips": []any{map[string]any{"subnet_id": "s", "ip_address": "10.0.0.77"}}})
	case "floatingips":
		maps.Copy(o, map[string]any{"floating_ip_address": "203.0.113.9", "port_id": nil})
	}
	maps.Copy(o, in)
	complete(o)
	f.add(at, o)
	answerWith(w, http.StatusCreated, map[string]any{k.one: o})
}

// complete adds what Neutron adds to what it is given.
func complete(o map[string]any) {
	if pairs, ok := o["allowed_address_pairs"].([]any); ok {
		for _, p := range pairs {
			p.(map[string]any)["mac_address"] = "fa:16:3e:00:00:01"
		}
	}
	if ips, ok := o["fixed_ips"].([]any); ok {
		for _, p := range ips {
			p.(map[string]any)["subnet_id"] = "s"
		}
	}
	if g, ok := o["external_gateway_info"].(map[string]any); ok {
		g["enable_snat"] = true
	}
}

func (f *fake) update(w http.ResponseWriter, r *http.Request, k kind, o, in map[string]any) {
	revision, _ := o["revision_number"].(float64)
	if m := r.Header.Get("If-Match"); m != "" && m != fmt.Sprintf("revision_number=%v", revision) {
		refuse(w, http.StatusPreconditionFailed, "RevisionNumberConstraintFailed", "Constrained to another revision")
		return
	}
	maps.Copy(o, in)
	complete(o)
	o["revision_number"] = revision + 1
	answerWith(w, http.StatusOK, map[string]any{k.one: o})
}

func (f *fake) delete(w http.ResponseWriter, k kind, at string, i int) {
	id := k.idOf(f.objects[at][i])
	for _, p := range f.objects["network/ports"] {
		if k.path == "routers" && p["device_id"] == id {
			refuse(w, http.StatusConflict, "RouterInUse", "Router "+id+" still has ports")
			return
		}
		if k.path == "networks" && p["network_id"] == id {
			refuse(w, http.StatusConflict, "NetworkInUse", "Unable to complete operation on network "+id+". There are one or more ports still in use on the network")
			return
		}
	}
	f.objects[at] = slices.Delete(f.objects[at], i, i+1)
	w.WriteHeader(http.StatusNoContent)
}

// joinRouter gives a router a port on a subnet, or takes it away; the subnet
// of a next hop stays.
func (f *fake) joinRouter(w http.ResponseWriter, router map[string]any, action string, subnet any) {
	on := func(p map[string]any) bool {
		return p["device_id"] == router["id"] && p["fixed_ips"].([]any)[0].(map[string]any)["subnet_id"] == subnet
	}
	ports := f.objects["network/ports"]
	i := slices.IndexFunc(ports, on)
	switch {
	case action == "add_router_interface" && i < 0:
		f.add("network/ports", map[string]any{"id": f.next(), "name": "", "project_id": ours, "device_id": router["id"], "device_owner": "network:router_interface",
			"fixed_ips": []any{map[string]any{"subnet_id": subnet, "ip_address": "10.0.0.1"}}})
	case action == "add_router_interface":
		refuse(w, http.StatusBadRequest, "BadRequest", "Router already has a port on this subnet")
		return
	case i < 0:
		refuse(w, http.StatusNotFound, "RouterInterfaceNotFoundForSubnet", "no interface")
		return
	default:
		if routes, _ := router["routes"].([]any); len(routes) > 0 {
			refuse(w, http.StatusConflict, "RouterInterfaceInUseByRoute", "in use by a route")
			return
		}
		f.objects["network/ports"] = slices.Delete(ports, i, i+1)
	}
	answerWith(w, http.StatusOK, map[string]any{})
}

func (f *fake) writeRule(w http.ResponseWriter, r *http.Request, parts []string, body map[string]any) {
	for _, g := range f.objects["network/security-groups"] {
		rules, _ := g["security_group_rules"].([]any)
		if r.Method == http.MethodDelete {
			if i := slices.IndexFunc(rules, func(o any) bool { return o.(map[string]any)["id"] == parts[1] }); i >= 0 {
				g["security_group_rules"] = slices.Delete(rules, i, i+1)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			continue
		}
		in, _ := body["security_group_rule"].(map[string]any)
		if in["security_group_id"] != g["id"] {
			continue
		}
		for _, o := range rules {
			if ruleOf(o.(map[string]any)) == ruleOf(in) {
				refuse(w, http.StatusConflict, "SecurityGroupRuleExists", "Security group rule already exists")
				return
			}
		}
		in["id"] = f.next()
		g["security_group_rules"] = append(rules, in)
		answerWith(w, http.StatusCreated, map[string]any{"security_group_rule": in})
		return
	}
	refuse(w, http.StatusNotFound, "NotFound", "not there")
}

// look gives the object with this name (or description) in a collection.
func (f *fake) look(collection, name string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, o := range f.objects[collection] {
		if o["name"] == name || o["description"] == name {
			return o
		}
	}
	return nil
}
