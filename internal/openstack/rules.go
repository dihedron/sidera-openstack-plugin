package openstack

import (
	"context"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type ruleIn struct {
	Direction string `sidera:"direction,enum=ingress|egress,default=ingress" doc:"ingress lets traffic in, egress lets it out"`
	Protocol  string `sidera:"protocol,required" doc:"tcp, udp, icmp, any, or the name or number of another one"`
	Ports     string `sidera:"ports" doc:"a port, such as 443, or a range, such as 8000-8999, for tcp, udp and sctp; unset is all of them"`
	Remote    string `sidera:"remote" doc:"the other side: a range such as 192.0.2.0/24, an address, or a security group by name or ID; required for ingress, where 0.0.0.0/0 is everybody"`
}

type securityGroupIn struct {
	Name        string   `sidera:"name,required" doc:"the name of the group, or the ID of one that is there"`
	State       string   `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	Description *string  `sidera:"description" doc:"the description; unset keeps the one there is"`
	Rules       []ruleIn `sidera:"rules" doc:"the rules: all of them, others are removed; the two that let everything out stay unless a rule here has the direction egress; unset keeps those there are"`
}

// rule is a rule of a security group in one spelling: Neutron and a course
// can write the same one in several ways.
type rule struct {
	direction string
	ip        string // IPv4 or IPv6
	protocol  string // a name, or a number that has none here; any
	ports     string // 443 or 8000-8999; "" for all
	remote    string // a range, or groupRemote and the ID of a group
}

const groupRemote = "group "

func (r rule) String() string {
	return strings.Join(strings.Fields(strings.Join([]string{r.direction, r.ip, r.protocol, r.ports, r.remote}, " ")), " ")
}

// protocols are the numbers of the protocols that have a name; that of ICMP
// is another for IPv6, and there it has several names.
var protocols = map[string]string{"1": "icmp", "6": "tcp", "17": "udp", "47": "gre", "50": "esp", "51": "ah", "58": "icmp", "112": "vrrp", "132": "sctp", "icmpv6": "icmp", "ipv6-icmp": "icmp", "": "any", "0": "any"}

// protocolName is the one name of a protocol.
func protocolName(p string) string {
	p = strings.ToLower(p)
	if name, ok := protocols[p]; ok {
		return name
	}
	return p
}

// everywhere are the ranges that hold every address.
var everywhere = map[string]string{"IPv4": "0.0.0.0/0", "IPv6": "::/0"}

// parse gives the rules that a rule of a course stands for: two, for IPv4 and
// for IPv6, when the other side is a group or, for egress, is not given.
// group gives the ID of a security group.
func (in ruleIn) parse(group func(string) (string, error)) ([]rule, error) {
	bad := func(format string, args ...any) ([]rule, error) {
		return nil, sdk.Errorf("invalid_argument", "rules: "+format, args...)
	}
	r := rule{direction: in.Direction, protocol: protocolName(in.Protocol)}
	if in.Protocol == "" {
		return bad("protocol is empty: write any for all of them")
	}
	if n, err := strconv.Atoi(r.protocol); err == nil && (n < 0 || n > 255) || strings.ContainsAny(r.protocol, " \t\n/") {
		return bad("%q is no protocol", in.Protocol)
	}
	if in.Ports != "" {
		from, to, isRange := strings.Cut(in.Ports, "-")
		if !isRange {
			to = from
		}
		a, err1 := strconv.ParseUint(from, 10, 16)
		b, err2 := strconv.ParseUint(to, 10, 16)
		switch {
		case r.protocol != "tcp" && r.protocol != "udp" && r.protocol != "sctp":
			return bad("the protocol %s has no ports", r.protocol)
		case err1 != nil || err2 != nil || a == 0 || a > b:
			return bad("ports %q: want a port, 1 to 65535, or a range such as 8000-8999", in.Ports)
		}
		r.ports = portRange(int(a), int(b)) //nolint:gosec // 16 bits each
	}
	if in.Remote == "" {
		if r.direction != "egress" {
			return bad("remote is needed to let %s in: everybody is 0.0.0.0/0", r.protocol)
		}
		return r.both(func(ip string) string { return everywhere[ip] }), nil
	}
	if p, err := prefix(in.Remote); err == nil {
		r.ip = "IPv4"
		if p.Addr().Is6() {
			r.ip = "IPv6"
		}
		r.remote = p.Masked().String()
		return []rule{r}, nil
	}
	if strings.Contains(in.Remote, "/") {
		return bad("remote %q: want a range such as 192.0.2.0/24, an address, or a security group", in.Remote)
	}
	id, err := group(in.Remote)
	if err != nil {
		return nil, err
	}
	return r.both(func(string) string { return groupRemote + id }), nil
}

// both is a rule for IPv4 and for IPv6.
func (r rule) both(remote func(ip string) string) []rule {
	out := make([]rule, 0, 2)
	for _, ip := range []string{"IPv4", "IPv6"} {
		r.ip, r.remote = ip, remote(ip)
		out = append(out, r)
	}
	return out
}

// prefix reads a range, or an address as the range with only it.
func prefix(text string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(text); err == nil && a.Zone() == "" {
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	return netip.ParsePrefix(text)
}

// portRange writes a range in one way: "" for all ports, one number for one.
func portRange(from, to int) string {
	switch {
	case from <= 1 && to == 65535:
		return ""
	case from == to:
		return strconv.Itoa(from)
	}
	return strconv.Itoa(from) + "-" + strconv.Itoa(to)
}

// ruleOf reads a rule of Neutron. What a course cannot write, such as the type
// of an ICMP message or a group of addresses, gives a rule that none is equal
// to, so that it counts as one more than asked for.
func ruleOf(o object) rule {
	r := rule{direction: o.text("direction"), ip: o.text("ethertype"), protocol: protocolName(o.text("protocol"))}
	from, to := o.text("port_range_min"), o.text("port_range_max")
	switch {
	case r.protocol == "icmp" && from+to != "":
		r.ports = "type " + from + " code " + to
	case from+to != "":
		a, _ := strconv.Atoi(from)
		b, _ := strconv.Atoi(to)
		r.ports = portRange(a, b)
	}
	switch cidr := o.text("remote_ip_prefix"); {
	case o.text("remote_group_id") != "":
		r.remote = groupRemote + o.text("remote_group_id")
	case o.text("remote_address_group_id") != "":
		r.remote = "addresses " + o.text("remote_address_group_id")
	case cidr == "":
		r.remote = everywhere[r.ip]
	default:
		r.remote = cidr
		if p, err := prefix(cidr); err == nil {
			r.remote = p.Masked().String()
		}
	}
	return r
}

// body is a rule as Neutron takes it.
func (r rule) body(group string) map[string]any {
	b := map[string]any{"security_group_id": group, "direction": r.direction, "ethertype": r.ip}
	if r.protocol != "any" {
		b["protocol"] = r.protocol
		if r.protocol == "icmp" && r.ip == "IPv6" {
			b["protocol"] = "ipv6-icmp"
		}
	}
	if r.ports != "" {
		from, to, isRange := strings.Cut(r.ports, "-")
		if !isRange {
			to = from
		}
		b["port_range_min"], _ = strconv.Atoi(from) // parse has read them
		b["port_range_max"], _ = strconv.Atoi(to)
	}
	if id, ok := strings.CutPrefix(r.remote, groupRemote); ok {
		b["remote_group_id"] = id
	} else {
		b["remote_ip_prefix"] = r.remote
	}
	return b
}

func securityGroup(ctx sdk.Ctx, s *session, in securityGroupIn, write bool) (sdk.Plan[objectOut], error) {
	w := want{kind: "security_group", name: in.Name, present: in.State != "absent", description: in.Description}
	if in.Rules != nil && w.present {
		// before anything is made: a rule that is wrong must not leave a group without rules
		if _, err := s.rules(ctx, in, nil, write); err != nil {
			return sdk.Plan[objectOut]{}, err
		}
		w.parts = func(ctx context.Context, o object, write bool) (string, error) { return s.keepRules(ctx, in, o, write) }
	}
	return s.ensure(ctx, ctx.Key(), w, write)
}

// rules are the rules that the course asks for, each once. A rule may name the
// group itself, which o is, or nil when it is still to be made.
func (s *session) rules(ctx context.Context, in securityGroupIn, o object, write bool) ([]rule, error) {
	var out []rule
	for _, one := range in.Rules {
		rs, err := one.parse(func(name string) (string, error) {
			if name == in.Name {
				if o == nil {
					return "itself", nil
				}
				return o.text("id"), nil
			}
			return s.ref(ctx, "security_group", name, write)
		})
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// keepRules gives a group the rules of the course, and takes the others away:
// the new ones first, so that no traffic that both let through is cut off.
func (s *session) keepRules(ctx context.Context, in securityGroupIn, o object, write bool) (string, error) {
	wanted, err := s.rules(ctx, in, o, write)
	if err != nil {
		return "", err
	}
	egress := slices.ContainsFunc(wanted, func(r rule) bool { return r.direction == "egress" })
	diff := ""
	var have []rule
	var extra []object
	for _, h := range o.objects("security_group_rules") {
		r := ruleOf(h)
		have = append(have, r)
		open := r.direction == "egress" && r.protocol == "any" && r.remote == everywhere[r.ip]
		if !slices.Contains(wanted, r) && (egress || !open) {
			extra = append(extra, h)
		}
	}
	for _, r := range wanted {
		if slices.Contains(have, r) {
			continue
		}
		diff += "+ rule: " + r.String() + "\n"
		if !write {
			continue
		}
		_, err := s.do(ctx, http.MethodPost, "network", "security-group-rules", map[string]any{"security_group_rule": r.body(o.text("id"))}, nil)
		// a rule is its own key: one that is there already is what was asked for
		if err != nil && refusalType(err) != "SecurityGroupRuleExists" {
			return "", within("add the rule "+r.String(), err)
		}
	}
	for _, h := range extra {
		diff += "- rule: " + ruleOf(h).String() + "\n"
		if !write {
			continue
		}
		if _, err := s.do(ctx, http.MethodDelete, "network", "security-group-rules/"+h.text("id"), nil, nil); err != nil && status(err) != http.StatusNotFound {
			return "", within("remove the rule "+ruleOf(h).String(), err)
		}
	}
	return diff, nil
}
