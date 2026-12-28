package openstack

import (
	"context"
	"encoding/base64"
	"regexp"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
	"golang.org/x/crypto/ssh"
)

type consoleIn struct {
	Server string `sidera:"server,required" doc:"the server, by name or ID"`
	Lines  int    `sidera:"lines,default=50" doc:"how many lines from the end"`
}

type consoleOut struct {
	Text string `sidera:"text" doc:"the end of the log"`
}

func console(ctx sdk.Ctx, s *session, in consoleIn) (consoleOut, error) {
	if in.Lines < 1 {
		return consoleOut{}, sdk.Errorf("invalid_argument", "lines %d: want 1 or more", in.Lines)
	}
	o, err := s.find(ctx, "server", in.Server)
	if err != nil {
		return consoleOut{}, err
	}
	if o == nil {
		return consoleOut{}, sdk.Errorf("not_found", "there is no server %s", in.Server)
	}
	text, err := s.consoleLog(ctx, o.text("id"), in.Lines)
	return consoleOut{Text: text}, err
}

// consoleLog gives the last lines of the console of a server, and all of it
// for 0.
func (s *session) consoleLog(ctx context.Context, id string, lines int) (string, error) {
	args := map[string]any{}
	if lines > 0 {
		args["length"] = lines
	}
	a, err := s.action(ctx, kinds["server"], id, "os-getConsoleOutput", args, nil)
	if err != nil {
		return "", err
	}
	var out struct {
		Output string `json:"output"`
	}
	if err := decode(a.body, &out); err != nil {
		return "", sdk.Errorf("openstack", "%s: the console of server %s: %v", s.base, id, err)
	}
	return out.Output, nil
}

const (
	keysBegin = "-----BEGIN SSH HOST KEY KEYS-----"
	keysEnd   = "-----END SSH HOST KEY KEYS-----"
)

// hostKey finds a public key of a kind that fits in the metadata; one of RSA
// is longer than the 255 characters that a value may have.
var hostKey = regexp.MustCompile(`(ssh-ed25519|ecdsa-sha2-nistp(?:256|384|521)) (AAAA[A-Za-z0-9+/]+={0,2})`)

// hostKeys reads the host keys that cloud-init prints on the console at the
// first start, by the name of their kind: ed25519, ecdsa. It gives nil until
// the lines are complete, and takes only the first ones: whatever comes later
// may have been printed by anyone on the server.
func hostKeys(log string) map[string]string {
	_, after, ok := strings.Cut(log, keysBegin)
	if !ok {
		return nil
	}
	block, _, ok := strings.Cut(after, keysEnd)
	if !ok {
		return nil
	}
	keys := map[string]string{}
	for line := range strings.Lines(block) {
		m := hostKey.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		// a message of the kernel may have cut the line in two
		raw, err := base64.StdEncoding.DecodeString(m[2])
		if err != nil {
			continue
		}
		if k, err := ssh.ParsePublicKey(raw); err != nil || k.Type() != m[1] {
			continue
		}
		name := "ed25519"
		if strings.HasPrefix(m[1], "ecdsa") {
			name = "ecdsa"
		}
		if value := m[1] + " " + m[2]; keys[name] == "" && len(value) <= 255 {
			keys[name] = value
		}
	}
	return keys
}

// learnKeys waits for the host keys on the console of a server that this call
// has made, and keeps them in its metadata, where the server cannot change
// them. They come through the API, never over the network that SSH uses.
func (s *session) learnKeys(ctx context.Context, id string) error {
	var keys map[string]string
	err := s.until(ctx, "its host keys on the console, which cloud-init prints at the first start (an image that does not needs another way: leave wait out, and supply the keys)", func() (bool, error) {
		log, err := s.consoleLog(ctx, id, 0)
		if err != nil {
			return false, err
		}
		keys = hostKeys(log)
		return keys != nil, nil
	})
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return sdk.Errorf("openstack", "the console has no host key of the kinds Ed25519 and ECDSA")
	}
	set := map[string]string{}
	for name, key := range keys {
		set[metaHostKey+name] = key
	}
	return s.setMetadata(ctx, "servers/"+id+"/metadata", set)
}
