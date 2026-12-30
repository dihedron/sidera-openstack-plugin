package openstack

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack"
	"github.com/gophercloud/gophercloud/v2/openstack/identity/v3/tokens"
)

// maxAnswer is the longest answer the plugin reads, in bytes: far more than
// any page of a list, and little enough not to fill the controller's memory.
const maxAnswer = 32 << 20

type connectIn struct {
	AuthURL          string        `sidera:"auth_url,required" doc:"the address of Keystone, version 3, such as https://keystone.example.org:5000/v3"`
	CredentialID     string        `sidera:"credential_id" doc:"the ID of an application credential, which belongs to one project"`
	CredentialSecret sdk.Secret    `sidera:"credential_secret" doc:"its secret, such as secret(\"env:OS_SECRET\")"`
	User             string        `sidera:"user" doc:"the name of a user, instead of an application credential"`
	Password         sdk.Secret    `sidera:"password" doc:"the password of user"`
	UserDomain       string        `sidera:"user_domain,default=Default" doc:"the name of the domain of user"`
	Project          string        `sidera:"project" doc:"the name of the project, needed with user"`
	ProjectDomain    string        `sidera:"project_domain,default=Default" doc:"the name of the domain of project"`
	Region           string        `sidera:"region" doc:"the region; needed when the cloud has more than one"`
	Interface        string        `sidera:"interface,enum=public|internal,default=public" doc:"which addresses of the catalog to use"`
	CACert           sdk.Secret    `sidera:"ca_cert" doc:"PEM certificate of the CA of the cloud, if it is not a public one: the only one trusted then"`
	Owner            string        `sidera:"owner" doc:"a name, such as sidera-web, that marks what the plugin creates; what lacks the mark is never changed or deleted"`
	Timeout          time.Duration `sidera:"timeout,default=60s" doc:"how long one request may take; waiting for a server has the deadline of the operation instead"`
}

// ownerName is what an owner may be: it becomes a tag of Neutron, where a
// comma separates tags and older versions stop at 60 characters.
var ownerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,49}$`)

// session is one endpoint: a project of a cloud, in one region. It signs in
// at the first request, and several operations may use it at once.
type session struct {
	in   connectIn
	base string // the address of Keystone, without the version
	http http.Client
	poll time.Duration // between two looks at what the course waits for, at first

	mu      sync.Mutex // guards what follows until the sign-in has filled it
	c       *gophercloud.ProviderClient
	catalog []tokens.CatalogEntry
	project string // the ID of the project
}

// connect checks the arguments and makes no request: an endpoint that a
// simulation or a branch of the course never uses costs nothing.
func connect(_ context.Context, in connectIn) (*session, error) {
	bad := func(format string, args ...any) (*session, error) {
		return nil, sdk.Errorf("invalid_argument", format, args...)
	}
	u, err := url.Parse(in.AuthURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return bad("auth_url: want an address such as https://keystone.example.org:5000/v3")
	}
	if err := secure(u); err != nil {
		return nil, err
	}
	base := strings.TrimSuffix(strings.TrimSuffix(in.AuthURL, "/"), "/v3")
	if strings.HasSuffix(base, "/v2.0") {
		return bad("auth_url %q: version 2 of Keystone is not supported: give the address of version 3", in.AuthURL)
	}
	credential, user := in.CredentialID != "" || len(in.CredentialSecret) > 0, in.User != "" || len(in.Password) > 0
	switch {
	case credential && user:
		return bad("credential_id and user: give one of them")
	case !credential && !user:
		return bad("give credential_id and credential_secret, or user, password and project")
	case credential && (in.CredentialID == "" || len(in.CredentialSecret) == 0):
		return bad("credential_id and credential_secret go together")
	case credential && in.Project != "":
		return bad("project: an application credential belongs to one project already")
	case user && (in.User == "" || len(in.Password) == 0 || in.Project == ""):
		return bad("user, password and project go together")
	case in.Owner != "" && !ownerName.MatchString(in.Owner):
		return bad("owner %q: want at most 50 letters, digits, dots, dashes and underscores", in.Owner)
	case in.Timeout <= 0:
		return bad("timeout: want more than 0")
	}
	transport := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: 30 * time.Second,
		ForceAttemptHTTP2:   true,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	}
	if len(in.CACert) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(in.CACert) {
			return bad("ca_cert: want a certificate in PEM")
		}
		transport.TLSClientConfig.RootCAs = pool
	}
	return &session{in: in, base: base, poll: 2 * time.Second, http: http.Client{
		Transport:     record(guard{transport}),
		Timeout:       in.Timeout,
		CheckRedirect: stay,
	}}, nil
}

// secure refuses an address that would carry the token, or the password, in
// clear over a network.
func secure(u *url.URL) error {
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()) {
		return nil
	}
	return sdk.Errorf("invalid_argument", "%s://%s: the token would travel in clear: only https is accepted", u.Scheme, u.Host)
}

// guard is what every request goes through, those of gophercloud included:
// it refuses an address without TLS, wherever it came from, and cuts an
// answer that is too long.
type guard struct{ next http.RoundTripper }

func (g guard) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := secure(r.URL); err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	resp, err := g.next.RoundTrip(r)
	if err == nil {
		resp.Body = http.MaxBytesReader(nil, resp.Body, maxAnswer)
	}
	return resp, err
}

// record shows the requests of an operation, with their answers, on the page of
// the run. The bodies of Keystone's tokens have the credential and the catalog;
// adminPass is the password that Nova makes for a new server, and user_data is
// in base64, where sidera would not know a secret.
func record(next http.RoundTripper) http.RoundTripper {
	return sdk.HTTPRecorder{
		Next:         next,
		SignIn:       func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/auth/tokens") },
		SecretFields: []string{"adminPass", "user_data"},
	}
}

// stay follows a redirect on the same host only: the token is for the host
// that the catalog names.
func stay(r *http.Request, via []*http.Request) error {
	from := via[0].URL
	if r.URL.Scheme != from.Scheme || r.URL.Host != from.Host {
		return sdk.Errorf("openstack", "%s sends to another host, %s: not followed", from.Host, r.URL.Host)
	}
	if len(via) >= 5 {
		return sdk.Errorf("openstack", "%s: too many redirects", from.Host)
	}
	return nil
}

// open signs in, unless the session has already, and gives the client. An
// attempt that failed is made again by the next operation.
func (s *session) open(ctx context.Context) (*gophercloud.ProviderClient, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c != nil {
		return s.c, nil
	}
	c := &gophercloud.ProviderClient{
		IdentityBase:                s.base + "/",
		HTTPClient:                  s.http,
		ReauthBeforeTokenExpiration: time.Minute,
		MaxBackoffRetries:           maxRetries,
		RetryBackoffFunc: func(ctx context.Context, e *gophercloud.ErrUnexpectedResponseCode, _ error, n uint) error {
			return pause(ctx, *e, n)
		},
		RetryFunc: retry,
	}
	c.UserAgent.Prepend("sidera-openstack")
	c.UseTokenLock()
	opts := &gophercloud.AuthOptions{AllowReauth: true}
	if s.in.CredentialID != "" {
		opts.ApplicationCredentialID, opts.ApplicationCredentialSecret = s.in.CredentialID, string(s.in.CredentialSecret)
	} else {
		opts.Username, opts.Password, opts.DomainName = s.in.User, string(s.in.Password), s.in.UserDomain
		opts.Scope = &gophercloud.AuthScope{ProjectName: s.in.Project, DomainName: s.in.ProjectDomain}
	}
	if err := openstack.AuthenticateV3(ctx, c, opts, gophercloud.EndpointOpts{}); err != nil {
		if gophercloud.ResponseCodeIs(err, http.StatusUnauthorized) {
			return nil, sdk.Errorf("forbidden", "%s: Keystone refuses the sign-in: the credential is wrong, expired or revoked", s.base)
		}
		if gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
			return nil, sdk.Errorf("endpoint_unreachable", "%s: there is no Keystone of version 3 at this address: look at auth_url", s.base)
		}
		return nil, s.failed(ctx, "sign in", err)
	}
	// from here on there is a token, which an error must not leave behind
	err := s.scope(c)
	if err != nil {
		return nil, errors.Join(err, revoke(ctx, c))
	}
	s.c = c
	return c, nil
}

// scope reads from the answer to the sign-in the project, and the catalog
// with its regions.
func (s *session) scope(c *gophercloud.ProviderClient) error {
	r, ok := c.GetAuthResult().(tokens.CreateResult)
	if !ok {
		return sdk.Errorf("openstack", "%s: Keystone gave no token", s.base)
	}
	project, err := r.ExtractProject()
	if err != nil || project == nil || project.ID == "" {
		return sdk.Errorf("openstack", "%s: the token of Keystone is for no project", s.base)
	}
	catalog, err := r.ExtractServiceCatalog()
	if err != nil {
		return sdk.Errorf("openstack", "%s: the catalog of Keystone: %v", s.base, err)
	}
	regions := map[string]bool{}
	for _, e := range catalog.Entries {
		for _, ep := range e.Endpoints {
			if r := cmp.Or(ep.RegionID, ep.Region); ep.Interface == s.in.Interface && r != "" {
				regions[r] = true
			}
		}
	}
	names := strings.Join(slices.Sorted(maps.Keys(regions)), ", ")
	switch {
	case s.in.Region == "" && len(regions) > 1:
		return sdk.Errorf("invalid_argument", "%s: the cloud has several regions: give region, one of %s", s.base, names)
	case s.in.Region != "" && !regions[s.in.Region]:
		return sdk.Errorf("invalid_argument", "%s: region %q has no %s addresses in the catalog, which has %s", s.base, s.in.Region, s.in.Interface, names)
	}
	s.project, s.catalog = project.ID, catalog.Entries
	return nil
}

// revoke ends the token of c, so that a copy of it is of no use.
func revoke(ctx context.Context, c *gophercloud.ProviderClient) error {
	c.ReauthFunc = nil // a token that has expired already needs no other one to end it
	identity, err := openstack.NewIdentityV3(c, gophercloud.EndpointOpts{})
	if err != nil {
		return err
	}
	err = tokens.Revoke(ctx, identity, c.Token()).Err
	if gophercloud.ResponseCodeIs(err, http.StatusUnauthorized) || gophercloud.ResponseCodeIs(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// disconnect ends the token, if there has been one.
func disconnect(ctx context.Context, s *session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.http.CloseIdleConnections()
	if s.c == nil {
		return nil
	}
	c := s.c
	s.c = nil
	if err := revoke(ctx, c); err != nil {
		return s.failed(ctx, "revoke the token", err)
	}
	return nil
}
