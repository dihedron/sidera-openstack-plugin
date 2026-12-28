package openstack

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// The metadata that the plugin gives to servers and volumes. Nova and Cinder
// take it with the creation, so that there is no moment without the marks.
const (
	metaOwner   = "sidera_owner"
	metaKey     = "sidera_key"       // the call that made it
	metaHostKey = "sidera_host_key_" // and ed25519 or ecdsa
)

// reserved says whether a key of the metadata is the plugin's: a course cannot
// set it, and it does not count as one that the course left out.
func reserved(key string) bool {
	return key == metaOwner || key == metaKey || strings.HasPrefix(key, metaHostKey)
}

// metadata is that of a server or a volume.
func (o object) metadata() map[string]string {
	out := map[string]string{}
	m, _ := o["metadata"].(map[string]any)
	for k := range m {
		out[k] = object(m).text(k)
	}
	return out
}

// marks are what a creation puts in the metadata.
func (s *session) marks(key string) map[string]string {
	m := map[string]string{}
	if key != "" {
		m[metaKey] = key
	}
	if s.in.Owner != "" {
		m[metaOwner] = s.in.Owner
	}
	return m
}

// post creates a server or a volume once, and gives its ID. If nobody knows
// what became of the request, it looks for the object with the key of the
// call, and never sends it again.
func (s *session) post(ctx context.Context, k kind, name, key string, body map[string]any, header map[string]string) (string, error) {
	a, err := s.do(ctx, http.MethodPost, k.service, k.path, body, header)
	if err == nil {
		var in map[string]object
		if err = decode(a.body, &in); err == nil && k.idOf(in[k.one]) != "" {
			return k.idOf(in[k.one]), nil
		}
		err = sdk.Errorf("openstack", "%s: POST %s /%s: the answer has no %s", s.base, k.service, k.path, k.one)
	}
	if c := status(err); c >= 400 && c < 500 || ctx.Err() != nil || key == "" {
		return "", err
	}
	all, lost := s.all(ctx, k, k.named(name))
	if lost != nil {
		return "", err
	}
	for _, o := range all {
		if o.metadata()[metaKey] == key {
			return k.idOf(o), nil
		}
	}
	return "", err
}

// action asks Nova or Cinder to do something with an object.
func (s *session) action(ctx context.Context, k kind, id, name string, args any, header map[string]string) (answer, error) {
	return s.do(ctx, http.MethodPost, k.service, k.path+"/"+id+"/action", map[string]any{name: args}, header)
}

// until asks done again and again, with pauses that grow, until it says so,
// fails, or the time of the operation is over. what is what it waits for.
func (s *session) until(ctx context.Context, what string, done func() (bool, error)) error {
	for pause := s.poll; ; pause = min(pause*5/4, 5*s.poll) {
		ok, err := done()
		if err != nil && ctx.Err() != nil {
			return fmt.Errorf("waiting for %s: %w", what, err)
		}
		if err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", what, ctx.Err())
		case <-time.After(pause):
		}
	}
}

// step is a change that an operation has found to be due: the line of the
// difference, and what makes it.
type step struct {
	diff string
	do   func(ctx context.Context) error
}

// steps are done in their order.
type steps []step

func (ss steps) diff() string {
	var b strings.Builder
	for _, s := range ss {
		b.WriteString(s.diff)
	}
	return b.String()
}

func (ss steps) do(ctx context.Context) error {
	for _, s := range ss {
		if err := s.do(ctx); err != nil {
			return err
		}
	}
	return nil
}
