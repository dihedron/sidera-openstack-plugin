package openstack

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// The metadata that a course or a person gives to a server, to say how it is
// reached and grouped. become is not among them: who can write metadata would
// decide what runs as root.
const (
	metaUser   = "sidera_user"
	metaPort   = "sidera_port"
	metaGroups = "sidera_groups"
	metaVar    = "sidera_var_"
)

// identifier is what the name of a variable of a host may be.
var identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// fleetIn has the arguments of connect, which a test compares with connectIn,
// and those of the source.
type fleetIn struct {
	AuthURL          string        `sidera:"auth_url,required" doc:"the address of Keystone, version 3, such as https://keystone.example.org:5000/v3"`
	CredentialID     string        `sidera:"credential_id" doc:"the ID of an application credential, which belongs to one project"`
	CredentialSecret sdk.Secret    `sidera:"credential_secret" doc:"its secret, such as secret(\"env:OS_SECRET\")"`
	User             string        `sidera:"os_user" doc:"the name of a user of the cloud, instead of an application credential"`
	Password         sdk.Secret    `sidera:"os_password" doc:"the password of os_user"`
	UserDomain       string        `sidera:"user_domain,default=Default" doc:"the name of the domain of os_user"`
	Project          string        `sidera:"project" doc:"the name of the project, needed with os_user"`
	ProjectDomain    string        `sidera:"project_domain,default=Default" doc:"the name of the domain of project"`
	Region           string        `sidera:"region" doc:"the region; needed when the cloud has more than one"`
	Interface        string        `sidera:"interface,enum=public|internal,default=public" doc:"which addresses of the catalog to use"`
	CACert           sdk.Secret    `sidera:"ca_cert" doc:"PEM certificate of the CA of the cloud, if it is not a public one: the only one trusted then"`
	Timeout          time.Duration `sidera:"timeout,default=60s" doc:"how long one request may take"`

	Owner   string            `sidera:"owner" doc:"only the servers with the mark of this owner are hosts; default: whatever the mark"`
	Select  map[string]string `sidera:"select" doc:"only the servers with all of this metadata are hosts, such as {role: web}; default: every server of the project"`
	Address string            `sidera:"address,enum=floating|fixed,default=floating" doc:"which address of a server SSH goes to"`
	Network string            `sidera:"network" doc:"the name of the network that the address is on; default: any"`
	Login   string            `sidera:"user" doc:"the login user of every host, unless the server has the metadata sidera_user"`
	Become  string            `sidera:"become" doc:"sudo or doas for every host"`
}

// endpoint are the arguments of connect among those of the source.
func (in fleetIn) endpoint() connectIn {
	return connectIn{AuthURL: in.AuthURL, CredentialID: in.CredentialID, CredentialSecret: in.CredentialSecret, User: in.User, Password: in.Password, UserDomain: in.UserDomain,
		Project: in.Project, ProjectDomain: in.ProjectDomain, Region: in.Region, Interface: in.Interface, CACert: in.CACert, Owner: in.Owner, Timeout: in.Timeout}
}

// fleet is the fleet source: one host for each server of the project that
// the settings select, in the order of their names.
func fleet(ctx context.Context, in fleetIn) (*sdk.Fleet, error) {
	s, err := connect(ctx, in.endpoint())
	if err != nil {
		return nil, err
	}
	// shortcut: a token that cannot be revoked now expires by itself, and the
	// fleet that was read with it is good
	defer func() { _ = disconnect(ctx, s) }()
	all, err := s.all(ctx, kinds["server"], nil)
	if err != nil {
		return nil, err
	}
	all = slices.DeleteFunc(all, func(o object) bool {
		meta := o.metadata()
		for k, v := range in.Select {
			if have, ok := meta[k]; !ok || have != v {
				return true
			}
		}
		return !s.own(o) || o.gone() || in.Owner != "" && meta[metaOwner] != in.Owner
	})
	f := &sdk.Fleet{}
	if len(all) == 0 {
		return f, nil
	}
	slices.SortFunc(all, func(a, b object) int { return strings.Compare(a.text("name"), b.text("name")) })
	list, err := s.all(ctx, kinds["flavor"], nil)
	if err != nil {
		return nil, err
	}
	flavors := map[string]string{} // names by ID
	for _, o := range list {
		flavors[o.text("id")] = o.text("name")
	}
	groups := map[string]bool{}
	for i, o := range all {
		if i > 0 && all[i-1].text("name") == o.text("name") {
			return nil, sdk.Errorf("ambiguous", "two servers have the name %s, and a host needs one of its own: their IDs are %s and %s. Rename one, or leave it out with select or owner", o.text("name"), all[i-1].text("id"), o.text("id"))
		}
		h, err := in.host(o, flavors)
		if err != nil {
			return nil, err
		}
		for _, g := range h.Groups {
			groups[g] = true
		}
		f.Hosts = append(f.Hosts, h)
	}
	for _, g := range slices.Sorted(maps.Keys(groups)) {
		f.Groups = append(f.Groups, sdk.FleetGroup{Name: g})
	}
	return f, nil
}

// host is the host that a server makes. A server without the address that
// the settings ask for is one that sidera lists and never dials, and not a
// fleet that fails.
func (in fleetIn) host(o object, flavors map[string]string) (sdk.FleetHost, error) {
	meta := o.metadata()
	bad := func(key, why string) (sdk.FleetHost, error) {
		return sdk.FleetHost{}, sdk.Errorf("invalid_argument", "server %s (ID %s): metadata %s %q: %s", clean(o.text("name")), o.text("id"), clean(key), clean(meta[key]), why)
	}
	of, _ := o["flavor"].(map[string]any)
	flavor := object(of).text("id")
	h := sdk.FleetHost{Name: o.text("name"), Address: o.address(in.Address, in.Network), User: cmp.Or(meta[metaUser], in.Login), Become: in.Become, HostKeys: o.hostKeys(), Vars: map[string]any{
		"openstack_id":     o.text("id"),
		"openstack_zone":   o.text("OS-EXT-AZ:availability_zone"),
		"openstack_flavor": cmp.Or(flavors[flavor], flavor), // one that the cloud no longer offers has its ID only
	}}
	if h.Address == "" {
		h.Unreachable = fmt.Sprintf("server %s, in the state %s, has no %s address", h.Name, o.text("status"), in.Address)
		if in.Network != "" {
			h.Unreachable += " on the network " + in.Network
		}
	}
	if p, ok := meta[metaPort]; ok {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return bad(metaPort, "want a port, 1 to 65535")
		}
		h.Port = int32(n)
	}
	for g := range strings.SplitSeq(meta[metaGroups], ",") {
		if g = strings.TrimSpace(g); g != "" && !slices.Contains(h.Groups, g) {
			h.Groups = append(h.Groups, g)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(meta)) {
		name, ok := strings.CutPrefix(k, metaVar)
		switch {
		case !ok:
			continue
		case !identifier.MatchString(name):
			return bad(k, "the name after "+metaVar+" must be an identifier")
		case strings.HasPrefix(name, "openstack_"):
			return bad(k, "names that start with openstack_ are the plugin's")
		}
		h.Vars[name] = meta[k]
	}
	return h, nil
}
