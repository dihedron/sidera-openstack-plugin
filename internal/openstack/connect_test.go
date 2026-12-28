package openstack

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// failsWith checks the kind of an error, and that its message has each text.
func failsWith(t *testing.T, err error, kind string, texts ...string) {
	t.Helper()
	var e *sdk.Error
	if !errors.As(err, &e) || e.Kind != kind {
		t.Errorf("got %v, want an error of the kind %s", err, kind)
		return
	}
	for _, text := range texts {
		if !strings.Contains(err.Error(), text) {
			t.Errorf("%q does not say %q", err, text)
		}
	}
	if strings.Contains(err.Error(), "right") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("%q has the secret in it", err)
	}
}

// What connect refuses, without a request.
func TestConnectRefuses(t *testing.T) {
	good := connectIn{AuthURL: "https://keystone.example.org:5000/v3", CredentialID: "c", CredentialSecret: sdk.Secret("s3cret"), Interface: "public", Timeout: time.Second}
	if s, err := connect(t.Context(), good); err != nil || s.base != "https://keystone.example.org:5000" {
		t.Fatalf("%+v, %v", s, err)
	}
	for name, c := range map[string]struct {
		change func(*connectIn)
		say    string
	}{
		"no address":        {func(in *connectIn) { in.AuthURL = "keystone" }, "auth_url"},
		"a user in it":      {func(in *connectIn) { in.AuthURL = "https://user@k.example.org/v3" }, "auth_url"},
		"no TLS":            {func(in *connectIn) { in.AuthURL = "http://keystone.example.org/v3" }, "only https"},
		"another scheme":    {func(in *connectIn) { in.AuthURL = "ftp://localhost/v3" }, "only https"},
		"version 2":         {func(in *connectIn) { in.AuthURL = "https://keystone.example.org/v2.0/" }, "version 2"},
		"both":              {func(in *connectIn) { in.User = "u" }, "give one of them"},
		"neither":           {func(in *connectIn) { in.CredentialID, in.CredentialSecret = "", nil }, "give credential_id"},
		"no secret":         {func(in *connectIn) { in.CredentialSecret = nil }, "go together"},
		"project":           {func(in *connectIn) { in.Project = "p" }, "one project already"},
		"no project":        {func(in *connectIn) { *in = connectIn{AuthURL: in.AuthURL, User: "u", Password: in.CredentialSecret} }, "go together"},
		"owner":             {func(in *connectIn) { in.Owner = "a,b" }, "owner"},
		"timeout":           {func(in *connectIn) { in.Timeout = 0 }, "timeout"},
		"not a certificate": {func(in *connectIn) { in.CACert = sdk.Secret("x") }, "ca_cert"},
	} {
		t.Run(name, func(t *testing.T) {
			in := good
			c.change(&in)
			_, err := connect(t.Context(), in)
			failsWith(t, err, "invalid_argument", c.say)
		})
	}
}

// The endpoint signs in at the first operation, once, however many run, and
// ends its token at the end.
func TestSignIn(t *testing.T) {
	f := newFake(t)
	s := f.session(t)
	if f.signed != 0 {
		t.Error("connect made a request")
	}
	if err := disconnect(t.Context(), f.session(t)); err != nil || len(f.revoked) != 0 {
		t.Errorf("an endpoint never used: %v, revoked %v", err, f.revoked)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.find(t.Context(), "network", "web"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if f.signed != 1 || s.project != ours {
		t.Errorf("signed in %d times, project %q", f.signed, s.project)
	}
	if err := disconnect(t.Context(), s); err != nil || len(f.revoked) != 1 || f.revoked[0] != "token-1" {
		t.Errorf("%v, revoked %v", err, f.revoked)
	}
	if err := disconnect(t.Context(), s); err != nil || len(f.revoked) != 1 {
		t.Errorf("twice: %v, revoked %v", err, f.revoked)
	}
}

// What Keystone is asked, with a credential and with a password.
func TestSignInBody(t *testing.T) {
	f := newFake(t)
	for want, change := range map[string]func(*connectIn){
		`{"auth":{"identity":{"application_credential":{"id":"cred","secret":"right"},"methods":["application_credential"]}}}`: func(*connectIn) {},
		`{"auth":{"identity":{"methods":["password"],"password":{"user":{"domain":{"name":"Default"},"name":"u","password":"right"}}},"scope":{"project":{"domain":{"name":"Other"},"name":"lab"}}}}`: func(in *connectIn) {
			in.User, in.Password, in.Project = "u", in.CredentialSecret, "lab"
			in.UserDomain, in.ProjectDomain = "Default", "Other"
			in.CredentialID, in.CredentialSecret = "", nil
		},
	} {
		if _, err := f.session(t, change).find(t.Context(), "network", "x"); err != nil {
			t.Fatal(err)
		}
		if got, _ := json.Marshal(f.auth); string(got) != want {
			t.Errorf("got  %s\nwant %s", got, want)
		}
	}
}

// A token that expires is replaced, and the request sent again.
func TestTokenExpires(t *testing.T) {
	f := newFake(t)
	f.add("network/networks", obj("n1", "web"))
	s := f.session(t)
	for range 2 {
		if o, err := s.find(t.Context(), "network", "web"); err != nil || o == nil {
			t.Fatalf("%v, %v", o, err)
		}
		clear(f.valid)
	}
	if f.signed != 2 {
		t.Errorf("signed in %d times, want 2", f.signed)
	}
	// and when the credential is gone meanwhile
	s.c.ReauthFunc = func(context.Context) error { return errors.New("nope") }
	_, err := s.find(t.Context(), "network", "web")
	failsWith(t, err, "forbidden", "expired")
}

// Step 1 of the specification: a wrong address, credential or certificate
// gives a clear error.
func TestSignInFails(t *testing.T) {
	try := func(s *session) error {
		_, err := s.find(t.Context(), "network", "web")
		return err
	}
	f := newFake(t)
	s := f.session(t, func(in *connectIn) { in.CredentialSecret = sdk.Secret("s3cret") })
	failsWith(t, try(s), "forbidden", "Keystone refuses", f.URL)
	failsWith(t, try(f.session(t, func(in *connectIn) { in.AuthURL = f.URL + "/nothing" })), "endpoint_unreachable", "no Keystone")
	failsWith(t, try(f.session(t, func(in *connectIn) { in.AuthURL = "http://127.0.0.1:1/v3" })), "endpoint_unreachable", "127.0.0.1:1")

	f.project = nil
	failsWith(t, try(f.session(t)), "openstack", "no project")
	if len(f.revoked) != 1 {
		t.Errorf("the token of a sign-in that failed: revoked %v", f.revoked)
	}
}

// The regions of the catalog.
func TestRegions(t *testing.T) {
	f := newFake(t)
	f.catalog = append(f.catalog, service("network", "RegionTwo", f.URL+"/network/v2.0"))
	f.add("network/networks", obj("n1", "web"))
	try := func(region string) error {
		o, err := f.session(t, func(in *connectIn) { in.Region = region }).find(t.Context(), "network", "web")
		if err == nil && o == nil {
			t.Error("not found")
		}
		return err
	}
	failsWith(t, try(""), "invalid_argument", "RegionOne, RegionTwo")
	failsWith(t, try("RegionThree"), "invalid_argument", "RegionThree")
	for _, r := range []string{"RegionOne", "RegionTwo"} {
		if err := try(r); err != nil {
			t.Error(err)
		}
	}
	_, err := f.session(t, func(in *connectIn) { in.Region = "RegionTwo" }).find(t.Context(), "server", "x")
	failsWith(t, err, "not_found", "no service compute")
}

// An address without TLS in the catalog is refused before the token goes there.
func TestCatalogWithoutTLS(t *testing.T) {
	f := newFake(t)
	f.catalog = []map[string]any{service("network", "R", "http://192.0.2.1:9696"), service("compute", "R", "::")}
	s := f.session(t)
	_, err := s.find(t.Context(), "network", "web")
	failsWith(t, err, "invalid_argument", "only https", "service network")
	_, err = s.find(t.Context(), "server", "web")
	failsWith(t, err, "openstack", "no usable address")
}

// The internal addresses, when the course asks for them.
func TestInterface(t *testing.T) {
	f := newFake(t)
	_, _ = f.session(t, func(in *connectIn) { in.Interface = "internal" }).find(t.Context(), "network", "web")
	if len(f.asked) != 1 || !strings.HasPrefix(f.asked[0], "GET /network/internal/v2.0/networks") {
		t.Errorf("%v", f.asked)
	}
}

// The certificate of the cloud is checked, against ca_cert when it is given.
func TestCertificate(t *testing.T) {
	f := bare()
	f.Server = httptest.NewUnstartedServer(f)
	// nothing but the post-quantum key exchange: the plugin must have it
	f.TLS = &tls.Config{MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}
	f.StartTLS()
	t.Cleanup(f.Close)
	f.serve(f.URL)
	_, err := f.session(t).find(t.Context(), "network", "web")
	failsWith(t, err, "endpoint_unreachable", "not trusted", "ca_cert")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Certificate().Raw})
	if _, err := f.session(t, func(in *connectIn) { in.CACert = ca }).find(t.Context(), "network", "web"); err != nil {
		t.Error(err)
	}
}

// A redirect is followed on the same host only: the token stays there.
func TestRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the other host was asked %s, token %q", r.URL, r.Header.Get("X-Auth-Token"))
	}))
	t.Cleanup(other.Close)
	f := newFake(t)
	f.add("network/networks", obj("n1", "web"))
	const call = "GET /network/v2.0/networks"
	f.replies[call] = []reply{{status: 302, header: map[string]string{"Location": other.URL}}}
	s := f.session(t)
	_, err := s.find(t.Context(), "network", "web")
	failsWith(t, err, "openstack", "not followed")
	f.replies[call] = []reply{{status: 302, header: map[string]string{"Location": f.URL + "/network/v2.0/networks?name=web"}}}
	if o, err := s.find(t.Context(), "network", "web"); err != nil || o == nil {
		t.Errorf("%v, %v", o, err)
	}
	for range 6 {
		f.replies[call] = append(f.replies[call], reply{status: 302, header: map[string]string{"Location": "/network/v2.0/networks"}})
	}
	_, err = s.find(t.Context(), "network", "web")
	failsWith(t, err, "openstack", "too many redirects")
}
