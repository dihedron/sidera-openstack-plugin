package openstack

import (
	"slices"
	"strings"
	"testing"
)

// Every state of Nova, brought to every state of a course: what is asked of
// Nova, in which order, that check mode asks nothing, and that the second call
// finds nothing to do.
func TestPowerStates(t *testing.T) {
	const refused = "refused"
	after := map[string]string{"running": "ACTIVE", "stopped": "SHUTOFF", "off": "SHUTOFF", "paused": "PAUSED", "shelved": "SHELVED"}
	for have, wants := range map[string]map[string]string{
		"ACTIVE":            {"running": "", "stopped": "os-stop", "off": "reboot os-stop", "paused": "pause", "shelved": "shelve"},
		"SHUTOFF":           {"running": "os-start", "stopped": "", "off": "", "paused": refused, "shelved": "shelve"},
		"PAUSED":            {"running": "unpause", "stopped": "unpause os-stop", "off": "unpause reboot os-stop", "paused": "", "shelved": "unpause shelve"},
		"SHELVED":           {"running": "unshelve", "stopped": "unshelve os-stop", "off": "unshelve reboot os-stop", "paused": refused, "shelved": ""},
		"SHELVED_OFFLOADED": {"running": "unshelve", "stopped": "unshelve os-stop", "off": "unshelve reboot os-stop", "paused": refused, "shelved": ""},
	} {
		for want, acts := range wants {
			t.Run(have+" to "+want, func(t *testing.T) {
				f := site(t)
				f.slow = 2
				o := obj("a", "web-1", map[string]any{"status": have, "metadata": map[string]any{metaOwner: "lab"}})
				f.add("compute/servers", o)
				s := f.quick(t, owner("lab"))
				in := serverIn{Name: "web-1", State: want}
				plan, err := server(ctx(t), s, in, false)
				if acts == refused {
					failsWith(t, err, "precondition", "only a server that runs can be paused")
					_, err = server(ctx(t), s, in, true)
					failsWith(t, err, "precondition", have)
					return
				}
				if err != nil || plan.Changed != (acts != "") || len(f.acts) > 0 {
					t.Fatalf("check mode: %+v, %v, asked %v", plan, err, f.acts)
				}
				p, err := server(ctx(t), s, in, true)
				if err != nil || p.Changed != plan.Changed || p.Diff != plan.Diff {
					t.Fatalf("%+v, %v, planned %+v", p, err, plan)
				}
				if got := strings.Join(f.acts, " "); got != acts {
					t.Errorf("asked %q, want %q", got, acts)
				}
				if st := object(f.objects["compute/servers"][0]).text("status"); !strings.HasPrefix(st, after[want]) {
					t.Errorf("it is %s", st)
				}
				if p, err := server(ctx(t), s, in, true); err != nil || p.Changed {
					t.Errorf("the second time: %+v, %v", p, err)
				}
			})
		}
	}
}

// A server of others is not touched, whatever the state, and a new one ends in
// the state that the course asks.
func TestPowerOfNewAndForeign(t *testing.T) {
	f := site(t)
	f.add("compute/servers", obj("a", "theirs", map[string]any{"status": "PAUSED", "metadata": map[string]any{}}))
	s := f.quick(t, owner("lab"))
	for _, st := range []string{"running", "stopped", "off", "shelved"} {
		_, err := server(ctx(t), s, serverIn{Name: "theirs", State: st}, true)
		failsWith(t, err, "precondition", "owner lab")
	}
	if len(f.acts) > 0 {
		t.Errorf("asked %v", f.acts)
	}
	p, err := server(ctx(t), s, web(func(in *serverIn) { in.State = "paused" }), true)
	if err != nil || !strings.Contains(p.Diff, "+ state: paused") || !slices.Equal(f.acts, []string{"pause"}) {
		t.Errorf("%+v, %v, asked %v", p, err, f.acts)
	}
}

// Other changes come after a server is woken, and before it goes down.
func TestPowerOrder(t *testing.T) {
	f := site(t)
	f.add("compute/servers", obj("a", "web-1", map[string]any{"status": "SHELVED_OFFLOADED", "metadata": map[string]any{metaOwner: "lab"}}))
	s := f.quick(t, owner("lab"))
	p, err := server(ctx(t), s, serverIn{Name: "web-1", State: "stopped", Metadata: map[string]string{"role": "db"}}, true)
	want := "~ server web-1\n- status: SHELVED_OFFLOADED\n+ status: ACTIVE\n+ metadata.role: db\n- status: ACTIVE\n+ status: SHUTOFF\n"
	if err != nil || p.Diff != want {
		t.Errorf("%v\n%s", err, p.Diff)
	}
}
