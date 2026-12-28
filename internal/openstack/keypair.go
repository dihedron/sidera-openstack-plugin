package openstack

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/dihedron/sidera/pkg/sdk"
)

type keyPairIn struct {
	Name      string `sidera:"name,required" doc:"the name of the key pair"`
	State     string `sidera:"state,enum=present|absent,default=present" doc:"present or absent"`
	PublicKey string `sidera:"public_key,required" doc:"the public key, as ssh-keygen writes it; an absent key pair needs it too, as only this key is deleted"`
}

// keyPair keeps a key pair. Nova has no mark for one, and its name is unique
// for the user: the key itself says whose it is.
func keyPair(ctx sdk.Ctx, s *session, in keyPairIn, write bool) (sdk.Plan[objectOut], error) {
	none := sdk.Plan[objectOut]{}
	key := publicKey(in.PublicKey)
	if key == "" {
		return none, sdk.Errorf("invalid_argument", "public_key: want a public key as ssh-keygen writes it, such as ssh-ed25519 AAAA...")
	}
	k := kinds["key_pair"]
	o, err := s.find(ctx, "key_pair", in.Name)
	if err != nil {
		return none, err
	}
	if o != nil && publicKey(o.text("public_key")) != key {
		return none, sdk.Errorf("precondition", "key pair %s holds another public key, and a key pair cannot change: delete it first", in.Name)
	}
	p := sdk.Plan[objectOut]{Changed: true}
	switch {
	case o == nil && in.State == "absent":
		return none, nil
	case o != nil && in.State != "absent":
		out, err := k.out(o)
		return sdk.Plan[objectOut]{Out: out}, err
	case o != nil:
		p.Diff = "- key pair " + in.Name + "\n"
		if !write {
			return p, nil
		}
		if _, err := s.do(ctx, http.MethodDelete, k.service, k.path+"/"+url.PathEscape(in.Name), nil, nil); err != nil && status(err) != http.StatusNotFound {
			return p, within("delete key pair "+in.Name, err)
		}
		return p, nil
	}
	p.Diff, p.Out = "+ key pair "+in.Name+"\n+ public_key: "+key+"\n", objectOut{Exists: true}
	if !write {
		return p, nil
	}
	_, err = s.do(ctx, http.MethodPost, k.service, k.path, map[string]any{k.one: map[string]string{"name": in.Name, "public_key": strings.TrimSpace(in.PublicKey)}}, nil)
	// its name finds it, whether or not the answer came
	made, lost := s.find(ctx, "key_pair", in.Name)
	switch {
	case lost == nil && made != nil && publicKey(made.text("public_key")) == key:
		p.Out, err = k.out(made)
		return p, err
	case err == nil:
		err = lost
	}
	if err == nil {
		err = sdk.Errorf("concurrent_modification", "somebody else changed it meanwhile")
	}
	return p, within("create key pair "+in.Name, err)
}

// publicKey is the type and the key of a public key, without its comment, and
// "" if it is none.
func publicKey(text string) string {
	f := strings.Fields(text)
	if len(f) < 2 || strings.Contains(strings.TrimSpace(text), "\n") || !strings.HasPrefix(f[1], "AAAA") {
		return ""
	}
	return f[0] + " " + f[1]
}
