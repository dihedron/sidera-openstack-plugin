package openstack

import (
	"context"
	"slices"

	"github.com/dihedron/sidera/pkg/sdk"
)

// settled are the states of Nova that a server stays in until somebody acts,
// and that the plugin brings to the one that the course asks. A shelved server
// is SHELVED until Nova frees its host, which some clouds do at once and
// others after a while.
var settled = []string{"ACTIVE", "SHUTOFF", "PAUSED", "SHELVED", "SHELVED_OFFLOADED"}

// powerSteps are the changes that bring a server from have, a state of Nova,
// to want, a state of the course. wake lets a server that is paused or shelved
// run again, which other changes may need, so it comes first; rest comes after
// them.
//
// Each state other than running is reached from a server that runs: Nova
// refuses to stop a paused one, and would shelve it without a shutdown. Only
// to pause a server that is down is refused, as it would have to be started
// for it.
func (s *session) powerSteps(id, what, have, want string) (wake, rest steps, err error) {
	to := func(show, action string, args any, states ...string) step {
		return step{diff: "- status: " + have + "\n+ status: " + show + "\n", do: func(ctx context.Context) error {
			if _, err := s.action(ctx, kinds["server"], id, action, args, nil); err != nil {
				return within(action, err)
			}
			_, err := s.serverIs(ctx, id, states...)
			return within(action, err)
		}}
	}
	down := have == "SHUTOFF"
	shelved := have == "SHELVED" || have == "SHELVED_OFFLOADED"
	switch {
	case have == "BUILD": // only in check mode: it is on its way
		return nil, nil, nil
	case want == "paused" && have == "PAUSED", want == "shelved" && shelved, (want == "stopped" || want == "off") && down:
		return nil, nil, nil
	case want == "paused" && (down || shelved):
		return nil, nil, sdk.Errorf("precondition", "%s is in the state %s, and only a server that runs can be paused: start it first, with state = \"running\"", what, have)
	case have == "PAUSED":
		wake, have = steps{to("ACTIVE", "unpause", nil, "ACTIVE")}, "ACTIVE"
	case shelved:
		wake, have = steps{to("ACTIVE", "unshelve", nil, "ACTIVE")}, "ACTIVE"
	}
	switch want {
	case "running":
		if down {
			rest = steps{to("ACTIVE", "os-start", nil, "ACTIVE")}
		}
	case "stopped":
		rest = steps{to("SHUTOFF", "os-stop", nil, "SHUTOFF")}
	case "off":
		// Nova has no call that cuts the power and leaves it off. A hard reboot
		// cuts it at once, and then the system is stopped while it starts.
		cut := to("power cut", "reboot", map[string]string{"type": "HARD"}, "ACTIVE")
		have = "power cut"
		rest = steps{cut, to("SHUTOFF", "os-stop", nil, "SHUTOFF")}
	case "paused":
		rest = steps{to("PAUSED", "pause", nil, "PAUSED")}
	case "shelved":
		rest = steps{to("SHELVED", "shelve", nil, "SHELVED_OFFLOADED", "SHELVED")}
	}
	return wake, rest, nil
}

// isSettled says whether a server stays in this state until somebody acts.
func isSettled(status string) bool { return slices.Contains(settled, status) }
