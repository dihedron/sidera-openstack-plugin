//go:build lab

package openstack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// lab is a session on the cloud that LAB describes: the directory
// secrets/devstack that the module devstack of the library writes.
func lab(t *testing.T) *session {
	t.Helper()
	dir := os.Getenv("LAB")
	if dir == "" {
		t.Fatal("LAB is not set: want the directory secrets/devstack of the lab")
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(filepath.Clean(dir), name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var at struct {
		AuthURL      string `json:"auth_url"`
		CredentialID string `json:"credential_id"`
		Region       string `json:"region"`
	}
	if err := json.Unmarshal(read("connection.json"), &at); err != nil {
		t.Fatal(err)
	}
	s, err := connect(t.Context(), connectIn{AuthURL: at.AuthURL, CredentialID: at.CredentialID, Region: at.Region,
		CredentialSecret: sdk.Secret(read("credential.secret")), CACert: read("ca.crt"), Interface: "public", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := disconnect(context.WithoutCancel(t.Context()), s); err != nil {
			t.Error(err)
		}
	})
	return s
}

// Every kind can be listed, and what the list has is found by its ID.
func TestLabRead(t *testing.T) {
	s := lab(t)
	for name, k := range kinds {
		out, err := list(ctx(t), s, listIn{Kind: name, Limit: 1000})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		t.Logf("%s: %d", name, out.Count)
		var all []object
		if err := json.Unmarshal([]byte(out.JSON), &all); err != nil {
			t.Fatal(err)
		}
		for _, o := range all[:min(3, len(all))] {
			if got, err := info(ctx(t), s, infoIn{Kind: name, Name: k.idOf(o)}); err != nil || got.ID != k.idOf(o) {
				t.Errorf("%s %s: %+v, %v", name, k.idOf(o), got, err)
			}
		}
	}
	for service, path := range map[string]string{"compute": "limits", "network": "extensions", "volume": "limits", "image": "schemas/image"} {
		if out, err := query(ctx(t), s, queryIn{Service: service, Path: path}); err != nil || !out.Exists {
			t.Errorf("%s: %+v, %v", service, out, err)
		}
	}
}
