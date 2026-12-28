package openstack

import (
	"context"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type networkIn struct {
	Name         string  `sidera:"name,required" doc:"the name of the network, or the ID of one that is there"`
	State        string  `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	Description  *string `sidera:"description" doc:"the description; unset keeps the one there is"`
	MTU          *int    `sidera:"mtu" doc:"the largest packet, in bytes; unset leaves it to the cloud"`
	PortSecurity *bool   `sidera:"port_security" doc:"whether new ports filter addresses and take security groups; unset leaves it to the cloud"`
	External     *bool   `sidera:"external" doc:"a network that leads out of the cloud; seldom allowed to a project"`
	Shared       *bool   `sidera:"shared" doc:"a network that every project can use; seldom allowed to a project"`
}

func network(ctx sdk.Ctx, s *session, in networkIn, write bool) (sdk.Plan[objectOut], error) {
	w := want{kind: "network", name: in.Name, present: in.State != "absent", description: in.Description}
	w.fields = optional(w.fields, "mtu", "mtu", in.MTU)
	w.fields = optional(w.fields, "port_security", "port_security_enabled", in.PortSecurity)
	w.fields = optional(w.fields, "external", "router:external", in.External)
	w.fields = optional(w.fields, "shared", "shared", in.Shared)
	return s.ensure(ctx, ctx.Key(), w, write)
}

type subnetIn struct {
	Name        string            `sidera:"name,required" doc:"the name of the subnet, or the ID of one that is there"`
	State       string            `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	Description *string           `sidera:"description" doc:"the description; unset keeps the one there is"`
	Network     string            `sidera:"network" doc:"the network, by name or ID; needed to make the subnet, and only its creation sets it"`
	CIDR        string            `sidera:"cidr" doc:"the range, such as 10.0.0.0/24; needed to make the subnet, and only its creation sets it"`
	Gateway     *string           `sidera:"gateway" doc:"the address of the gateway; \"\" for none; unset leaves it to the cloud, which takes the first address"`
	DNS         []string          `sidera:"dns" doc:"the addresses of the name servers, in the order in which they are asked; unset keeps those there are"`
	DHCP        *bool             `sidera:"dhcp" doc:"whether the cloud gives the addresses with DHCP; unset leaves it to the cloud, which does"`
	Pools       []string          `sidera:"pools" doc:"the ranges from which ports get their addresses, such as 10.0.0.100-10.0.0.199; unset is the whole range"`
	Routes      map[string]string `sidera:"routes" doc:"routes that the servers get, from a range to the address of the next hop; unset keeps those there are"`
}

func subnet(ctx sdk.Ctx, s *session, in subnetIn, write bool) (sdk.Plan[objectOut], error) {
	w := want{kind: "subnet", name: in.Name, present: in.State != "absent", description: in.Description}
	if !w.present {
		return s.ensure(ctx, ctx.Key(), w, write)
	}
	none := sdk.Plan[objectOut]{}
	if in.Network == "" || in.CIDR == "" {
		w.missing = "network and cidr are needed"
	}
	if in.Network != "" {
		id, err := s.ref(ctx, "network", in.Network, write)
		if err != nil {
			return none, err
		}
		w.fields = append(w.fields, field{arg: "network", name: "network_id", value: id, fixed: true})
	}
	if in.CIDR != "" {
		p, err := netip.ParsePrefix(in.CIDR)
		if err != nil || p != p.Masked() {
			return none, sdk.Errorf("invalid_argument", "cidr %q: want a range such as 10.0.0.0/24, with no bit set after its length", in.CIDR)
		}
		version := 4
		if p.Addr().Is6() {
			version = 6
		}
		w.fields = append(w.fields, field{arg: "cidr", name: "cidr", value: p.String(), fixed: true}, field{arg: "IP version", name: "ip_version", value: version, fixed: true})
	}
	if in.Gateway != nil {
		w.fields = append(w.fields, field{arg: "gateway", name: "gateway_ip", value: orNone(*in.Gateway)})
	}
	if in.DNS != nil {
		w.fields = append(w.fields, field{arg: "dns", name: "dns_nameservers", value: in.DNS, ordered: true})
	}
	w.fields = optional(w.fields, "dhcp", "enable_dhcp", in.DHCP)
	if in.Pools != nil {
		pools := []map[string]string{}
		for _, p := range in.Pools {
			start, end, ok := strings.Cut(p, "-")
			if !ok || !address(start) || !address(end) {
				return none, sdk.Errorf("invalid_argument", "pools: %q: want two addresses, such as 10.0.0.100-10.0.0.199", p)
			}
			pools = append(pools, map[string]string{"start": start, "end": end})
		}
		w.fields = append(w.fields, field{arg: "pools", name: "allocation_pools", value: pools})
	}
	if in.Routes != nil {
		w.fields = append(w.fields, field{arg: "routes", name: "host_routes", value: routes(in.Routes)})
	}
	return s.ensure(ctx, ctx.Key(), w, write)
}

// orNone is the text, or the null of JSON for an empty one.
func orNone(text string) any {
	if text == "" {
		return nil
	}
	return text
}

// address says whether text is an IP address.
func address(text string) bool {
	_, err := netip.ParseAddr(text)
	return err == nil
}

// routes are the routes of a course as Neutron writes them.
func routes(in map[string]string) []map[string]string {
	out := []map[string]string{}
	for _, to := range slices.Sorted(maps.Keys(in)) {
		out = append(out, map[string]string{"destination": to, "nexthop": in[to]})
	}
	return out
}

type routerIn struct {
	Name            string            `sidera:"name,required" doc:"the name of the router, or the ID of one that is there"`
	State           string            `sidera:"state,enum=present|absent,default=present" doc:"present or absent; an absent router first leaves its subnets"`
	Description     *string           `sidera:"description" doc:"the description; unset keeps the one there is"`
	ExternalNetwork *string           `sidera:"external_network" doc:"the network that leads out of the cloud, by name or ID; \"\" for none; unset keeps the one there is"`
	Subnets         []string          `sidera:"subnets" doc:"the subnets that the router joins, by name or ID: all of them; unset keeps those there are"`
	Routes          map[string]string `sidera:"routes" doc:"routes of the router, from a range to the address of the next hop: all of them; unset keeps those there are"`
}

func router(ctx sdk.Ctx, s *session, in routerIn, write bool) (sdk.Plan[objectOut], error) {
	w := want{kind: "router", name: in.Name, present: in.State != "absent", description: in.Description}
	w.empty = func(ctx context.Context, o object) error {
		if len(o.objects("routes")) > 0 { // a route keeps the subnet that its next hop is on
			if err := s.put(ctx, kinds["router"].at(o), map[string]any{"router": map[string]any{"routes": []any{}}}); err != nil {
				return err
			}
		}
		have, err := s.joined(ctx, o)
		if err != nil {
			return err
		}
		_, err = s.interfaces(ctx, o, "remove", have, true)
		return err
	}
	if !w.present {
		return s.ensure(ctx, ctx.Key(), w, write)
	}
	if in.ExternalNetwork != nil {
		var gateway any
		if *in.ExternalNetwork != "" {
			id, err := s.ref(ctx, "network", *in.ExternalNetwork, write)
			if err != nil {
				return sdk.Plan[objectOut]{}, err
			}
			gateway = map[string]any{"network_id": id}
		}
		w.fields = append(w.fields, field{arg: "external_network", name: "external_gateway_info", value: gateway})
	}
	var subnets []string // their IDs
	for _, name := range in.Subnets {
		id, err := s.ref(ctx, "subnet", name, write)
		if err != nil {
			return sdk.Plan[objectOut]{}, err
		}
		if !slices.Contains(subnets, id) {
			subnets = append(subnets, id)
		}
	}
	w.parts = func(ctx context.Context, o object, write bool) (string, error) {
		var add, remove []string
		if in.Subnets != nil {
			have, err := s.joined(ctx, o)
			if err != nil {
				return "", err
			}
			add = slices.DeleteFunc(slices.Clone(subnets), func(id string) bool { return slices.Contains(have, id) })
			remove = slices.DeleteFunc(have, func(id string) bool { return slices.Contains(subnets, id) })
		}
		// a new route may need a new subnet, and an old one its old subnet: so
		// the new subnets come first, and the old ones go last
		diff, err := s.interfaces(ctx, o, "add", add, write)
		if err != nil {
			return "", err
		}
		if in.Routes != nil {
			wanted, err := plain(routes(in.Routes))
			if err != nil {
				return "", err
			}
			have := o["routes"]
			if have == nil {
				have = []any{}
			}
			if !same(wanted, have, false) {
				diff += "- routes: " + show(have) + "\n+ routes: " + show(wanted) + "\n"
				if write {
					if err := s.put(ctx, kinds["router"].at(o), map[string]any{"router": map[string]any{"routes": wanted}}); err != nil {
						return "", err
					}
				}
			}
		}
		less, err := s.interfaces(ctx, o, "remove", remove, write)
		return diff + less, err
	}
	return s.ensure(ctx, ctx.Key(), w, write)
}

// interfaces makes a router join subnets (add) or leave them (remove). It
// gives the difference, and with write makes it.
func (s *session) interfaces(ctx context.Context, router object, action string, subnets []string, write bool) (string, error) {
	sign := map[string]string{"add": "+", "remove": "-"}[action]
	diff := ""
	for _, id := range subnets {
		diff += sign + " subnet: " + id + "\n"
		if write {
			if err := s.put(ctx, kinds["router"].at(router)+"/"+action+"_router_interface", map[string]any{"subnet_id": id}); err != nil {
				return "", err
			}
		}
	}
	return diff, nil
}

// put changes an object of Neutron without a look at its revision.
func (s *session) put(ctx context.Context, path string, body any) error {
	_, err := s.do(ctx, http.MethodPut, "network", path, body, nil)
	return err
}

// joined are the IDs of the subnets that a router joins; none for one that is
// still to be made.
func (s *session) joined(ctx context.Context, router object) ([]string, error) {
	if router == nil {
		return nil, nil
	}
	ports, err := s.all(ctx, kinds["port"], url.Values{"device_id": {router.text("id")}})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ports {
		// also network:router_interface_distributed, and
		// network:ha_router_replicated_interface; not network:router_gateway
		if !strings.Contains(p.text("device_owner"), "interface") || p.text("device_owner") == "network:router_ha_interface" {
			continue
		}
		for _, ip := range p.objects("fixed_ips") {
			if id := ip.text("subnet_id"); !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

type portIn struct {
	Name             string   `sidera:"name,required" doc:"the name of the port, or the ID of one that is there"`
	State            string   `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	Description      *string  `sidera:"description" doc:"the description; unset keeps the one there is"`
	Network          string   `sidera:"network" doc:"the network, by name or ID; needed to make the port, and only its creation sets it"`
	Addresses        []string `sidera:"addresses" doc:"the addresses of the port: all of them; unset lets the cloud choose one"`
	SecurityGroups   []string `sidera:"security_groups" doc:"the security groups, by name or ID: all of them; unset keeps those there are, and a new port gets the group default"`
	AllowedAddresses []string `sidera:"allowed_addresses" doc:"other addresses or ranges that the server may use, such as a virtual IP: all of them; unset keeps those there are"`
}

func port(ctx sdk.Ctx, s *session, in portIn, write bool) (sdk.Plan[objectOut], error) {
	w := want{kind: "port", name: in.Name, present: in.State != "absent", description: in.Description}
	if !w.present {
		return s.ensure(ctx, ctx.Key(), w, write)
	}
	none := sdk.Plan[objectOut]{}
	if in.Network == "" {
		w.missing = "network is needed"
	} else {
		id, err := s.ref(ctx, "network", in.Network, write)
		if err != nil {
			return none, err
		}
		w.fields = append(w.fields, field{arg: "network", name: "network_id", value: id, fixed: true})
	}
	pairs := func(addresses []string) []map[string]string {
		out := []map[string]string{}
		for _, a := range addresses {
			out = append(out, map[string]string{"ip_address": a})
		}
		return out
	}
	if in.Addresses != nil {
		for _, a := range in.Addresses {
			if !address(a) {
				return none, sdk.Errorf("invalid_argument", "addresses: %q: want an address", a)
			}
		}
		w.fields = append(w.fields, field{arg: "addresses", name: "fixed_ips", value: pairs(in.Addresses)})
	}
	if in.SecurityGroups != nil {
		ids := []string{}
		for _, g := range in.SecurityGroups {
			id, err := s.ref(ctx, "security_group", g, write)
			if err != nil {
				return none, err
			}
			ids = append(ids, id)
		}
		w.fields = append(w.fields, field{arg: "security_groups", name: "security_groups", value: ids})
	}
	if in.AllowedAddresses != nil {
		w.fields = append(w.fields, field{arg: "allowed_addresses", name: "allowed_address_pairs", value: pairs(in.AllowedAddresses)})
	}
	return s.ensure(ctx, ctx.Key(), w, write)
}

type floatingIPIn struct {
	Name    string  `sidera:"name,required" doc:"what tells it from the others: its description, as it has no name; or the ID or the address of one that is there"`
	State   string  `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	Network string  `sidera:"network" doc:"the external network that it is from, by name or ID; needed to make it, and only its creation sets it"`
	Port    *string `sidera:"port" doc:"the port that it leads to, by name or ID; \"\" for none; unset keeps the one there is"`
	Server  string  `sidera:"server" doc:"the server that it leads to, by name or ID, instead of port; the server must have one port"`
}

func floatingIP(ctx sdk.Ctx, s *session, in floatingIPIn, write bool) (sdk.Plan[objectOut], error) {
	w := want{kind: "floating_ip", name: in.Name, present: in.State != "absent"}
	if !w.present {
		return s.ensure(ctx, ctx.Key(), w, write)
	}
	none := sdk.Plan[objectOut]{}
	switch {
	case in.Port != nil && in.Server != "":
		return none, sdk.Errorf("invalid_argument", "port and server: give one of them")
	case in.Network == "":
		w.missing = "network is needed"
	default:
		id, err := s.ref(ctx, "network", in.Network, write)
		if err != nil {
			return none, err
		}
		w.fields = append(w.fields, field{arg: "network", name: "floating_network_id", value: id, fixed: true})
	}
	switch {
	case in.Port != nil && *in.Port == "":
		w.fields = append(w.fields, field{arg: "port", name: "port_id"})
	case in.Port != nil:
		id, err := s.ref(ctx, "port", *in.Port, write)
		if err != nil {
			return none, err
		}
		w.fields = append(w.fields, field{arg: "port", name: "port_id", value: id})
	case in.Server != "":
		id, err := s.portOf(ctx, in.Server, write)
		if err != nil {
			return none, err
		}
		w.fields = append(w.fields, field{arg: "server", name: "port_id", value: id})
	}
	return s.ensure(ctx, ctx.Key(), w, write)
}

// portOf gives the ID of the only port of a server.
func (s *session) portOf(ctx context.Context, server string, write bool) (string, error) {
	o, err := s.find(ctx, "server", server)
	if err != nil {
		return "", err
	}
	if o == nil {
		if write {
			return "", sdk.Errorf("not_found", "there is no server %s", server)
		}
		return "that of the server " + server + " (not made yet)", nil
	}
	ports, err := s.all(ctx, kinds["port"], url.Values{"device_id": {o.text("id")}})
	if err != nil {
		return "", err
	}
	if len(ports) != 1 {
		return "", sdk.Errorf("precondition", "server %s has %d ports: say which one with port", server, len(ports))
	}
	return ports[0].text("id"), nil
}
