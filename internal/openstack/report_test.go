package openstack

import (
	"fmt"
	"strings"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// The page of a run shows each request of an operation: the sign-in without its
// bodies, and the server that is made without what may be a secret.
func TestRequestsShown(t *testing.T) {
	f := site(t)
	t.Setenv("OS_SECRET", "right")
	got := sdktest.Requests(t, Plugin(), sdktest.Shell{}, fmt.Sprintf(`openstack.server(openstack.connect(auth_url = %q, credential_id = "cred", credential_secret = secret("env:OS_SECRET")),
		name = "web-1", image = "debian", flavor = "small", networks = ["web"], user_data = "#cloud-config")`, f.URL+"/identity/v3"))
	var signIn, post string
	for _, r := range got {
		switch {
		case strings.Contains(r, "POST "+f.URL+"/identity/v3/auth/tokens"):
			signIn += r
		case strings.Contains(r, "POST "+f.URL+"/compute/v2.1/servers\""):
			post += r
		}
	}
	if !strings.Contains(signIn, `"sign_in":true`) || strings.Contains(signIn, "cred") {
		t.Errorf("sign-in: %s", signIn)
	}
	for _, want := range []string{"web-1", "flavorRef", `user_data\": \"***`, `adminPass\": \"***`} {
		if !strings.Contains(post, want) {
			t.Errorf("no %s in %s", want, post)
		}
	}
	all := strings.Join(got, "\n")
	for token := range f.valid {
		if strings.Contains(all, token) {
			t.Errorf("the token %s is shown", token)
		}
	}
	if len(f.valid)+len(f.revoked) == 0 {
		t.Error("there was no token to look for")
	}
	for _, token := range f.revoked {
		if strings.Contains(all, token) {
			t.Errorf("the token %s is shown", token)
		}
	}
}
