package openstack

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/gophercloud/gophercloud/v2"
)

const (
	// maxRetries is how many times a request is sent again: with the pauses of
	// wait, about two minutes in all, unless the cloud asks for longer ones.
	maxRetries = 8
	// maxSaid is how much of the message of a cloud goes into an error.
	maxSaid = 500
)

// services are the types under which the catalog may list a service, the best
// first, and the version that its address lacks. A service that is not here
// has the type that the course gives, and the address as the catalog has it.
var services = map[string]struct {
	types   []string
	version string
}{
	"compute": {types: []string{"compute"}},
	"network": {types: []string{"network"}, version: "v2.0"},
	"image":   {types: []string{"image"}, version: "v2"},
	// volumev2 is a version that is gone, and volume was the first one
	"volume": {types: []string{"volumev3", "block-storage"}},
}

// versioned finds the version in the path of an address.
var versioned = regexp.MustCompile(`/v[0-9]+(\.[0-9]+)?(/|$)`)

// address is where a service answers, without a slash at the end. Call it
// after open.
func (s *session) address(service string) (string, error) {
	want := services[service]
	if want.types == nil {
		want.types = []string{service}
	}
	for _, t := range want.types {
		for _, e := range s.catalog {
			if e.Type != t {
				continue
			}
			for _, ep := range e.Endpoints {
				if ep.Interface != s.in.Interface || s.in.Region != "" && cmp.Or(ep.RegionID, ep.Region) != s.in.Region {
					continue
				}
				u, err := url.Parse(ep.URL)
				if err != nil || u.Host == "" {
					return "", sdk.Errorf("openstack", "%s: the catalog has no usable address for %s", s.base, service)
				}
				if err := secure(u); err != nil {
					return "", fmt.Errorf("the catalog of %s, service %s: %w", s.base, service, err)
				}
				at := strings.TrimSuffix(ep.URL, "/")
				if want.version != "" && !versioned.MatchString(u.Path) {
					at += "/" + want.version
				}
				return at, nil
			}
		}
	}
	return "", sdk.Errorf("not_found", "%s: the cloud has no service %s with a %s address in this region", s.base, service, s.in.Interface)
}

// answer is what a cloud answers to a request that it accepts.
type answer struct {
	body   []byte
	header http.Header
}

// do sends a request to a service, signing in first if it is the first one.
// path is under the address of the service, and may have a query. A refusal
// of the cloud is an error whose status code gives.
func (s *session) do(ctx context.Context, method, service, path string, body any, header map[string]string) (answer, error) {
	c, err := s.open(ctx)
	if err != nil {
		return answer{}, err
	}
	at, err := s.address(service)
	if err != nil {
		return answer{}, err
	}
	if service == "compute" && header == nil && strings.HasPrefix(path, "os-server-groups") {
		// older versions of the API do not know the soft policies, and refuse
		// even to list the groups when one has such a policy
		header = map[string]string{"X-OpenStack-Nova-API-Version": "2.15"}
	}
	what := method + " " + service + " /" + path
	resp, err := c.Request(ctx, method, at+"/"+path, &gophercloud.RequestOpts{
		JSONBody:         body,
		MoreHeaders:      header,
		KeepResponseBody: true,
		OkCodes:          []int{http.StatusOK, http.StatusCreated, http.StatusAccepted, http.StatusNoContent},
	})
	if err != nil {
		return answer{}, s.failed(ctx, what, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return answer{}, s.failed(ctx, what, err)
	}
	return answer{body: b, header: resp.Header}, nil
}

// decode reads JSON, with its numbers as they are written.
func decode(b []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return d.Decode(out)
}

// get reads a path of a service into out. Numbers stay as they are written,
// so that an object is given back as the cloud gave it.
func (s *session) get(ctx context.Context, service, path string, out any) error {
	a, err := s.do(ctx, http.MethodGet, service, path, nil, nil)
	if err != nil {
		return err
	}
	if err := decode(a.body, out); err != nil {
		return sdk.Errorf("openstack", "%s: GET %s /%s: the answer is not the JSON expected: %v", s.base, service, path, err)
	}
	return nil
}

// retry says whether to send again a request that failed, after a pause. Only
// a GET is: nobody knows whether anything else was carried out. (429, which
// says that nothing was, goes through pause directly.)
func retry(ctx context.Context, method, _ string, _ *gophercloud.RequestOpts, err error, n uint) error {
	var e gophercloud.ErrUnexpectedResponseCode
	if method != http.MethodGet || n > maxRetries || !errors.As(err, &e) {
		return err
	}
	switch e.Actual {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return pause(ctx, e, n)
	}
	return err
}

// pause waits before attempt n+1. It gives e back at once if the deadline
// would come first: what the cloud said is worth more than a timeout.
func pause(ctx context.Context, e gophercloud.ErrUnexpectedResponseCode, n uint) error {
	d := wait(e.ResponseHeader.Get("Retry-After"), n, time.Now())
	if end, ok := ctx.Deadline(); ok && time.Until(end) < d {
		return e
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// wait is how long to pause after failure n (from 1): what Retry-After says,
// in seconds or as a date, or half a second that doubles up to 30.
func wait(after string, n uint, now time.Time) time.Duration {
	if sec, err := strconv.Atoi(after); err == nil && sec >= 0 && sec <= 24*3600 {
		return time.Duration(sec) * time.Second
	}
	if t, err := http.ParseTime(after); err == nil {
		return max(0, t.Sub(now))
	}
	return min(500*time.Millisecond<<min(n-1, 10), 30*time.Second)
}

// refusal is an answer of the cloud that is an error: what the user reads, and
// the status and type for the code that has to tell one from another.
type refusal struct {
	error
	status int
	typ    string // Neutron's name of the error, such as RouterInUse
}

func (r *refusal) Unwrap() error { return r.error }

// status is the HTTP status of a refusal, and 0 for any other error.
func status(err error) int {
	var r *refusal
	if errors.As(err, &r) {
		return r.status
	}
	return 0
}

// refusalType is Neutron's name of a refusal, and "" for any other error.
func refusalType(err error) string {
	var r *refusal
	if errors.As(err, &r) {
		return r.typ
	}
	return ""
}

// failed turns an error of a request into the one that the user reads, with
// its kind (section 6 of the specification). what is the request.
func (s *session) failed(ctx context.Context, what string, err error) error {
	where := s.base + ": " + what
	var (
		own  *sdk.Error
		code gophercloud.ErrUnexpectedResponseCode
		cert *tls.CertificateVerificationError
		size *http.MaxBytesError
		// gophercloud wraps what a second sign-in says in types without Unwrap
		again *gophercloud.ErrUnableToReauthenticate
	)
	switch {
	case errors.As(err, &own): // of guard or stay, inside what net/http adds
		return sdk.Errorf(own.Kind, "%s: %s", where, own.Message)
	case errors.As(err, &again):
		return sdk.Errorf("forbidden", "%s: the token has expired, and Keystone gives no other one: %s", where, clean(again.ErrReauth.Error()))
	case errors.As(err, &code):
		return refused(where, code)
	case ctx.Err() != nil:
		return fmt.Errorf("%s: %w", where, err)
	case errors.As(err, &cert):
		return sdk.Errorf("endpoint_unreachable", "%s: the certificate is not trusted: %v: give the CA of the cloud as ca_cert", where, cert.Err)
	case errors.As(err, &size):
		return sdk.Errorf("openstack", "%s: the answer is longer than %d bytes", where, size.Limit)
	}
	return sdk.Errorf("endpoint_unreachable", "%s: %v", where, err)
}

// refused is the error for a status that is not one of success.
func refused(where string, e gophercloud.ErrUnexpectedResponseCode) error {
	message, typ := said(e.Body)
	if message == "" {
		message = http.StatusText(e.Actual)
	}
	kind := "openstack"
	switch {
	case typ == "OverQuota", e.Actual == http.StatusRequestEntityTooLarge,
		(e.Actual == http.StatusForbidden || e.Actual == http.StatusConflict) && strings.Contains(strings.ToLower(message), "quota"):
		kind = "quota"
	case e.Actual == http.StatusForbidden, e.Actual == http.StatusUnauthorized:
		kind = "forbidden"
	case e.Actual == http.StatusNotFound:
		kind = "not_found"
	case e.Actual == http.StatusPreconditionFailed:
		kind = "concurrent_modification"
	case e.Actual == http.StatusConflict:
		kind = "precondition"
	}
	id := cmp.Or(e.ResponseHeader.Get("X-Openstack-Request-Id"), e.ResponseHeader.Get("X-Compute-Request-Id"))
	if id != "" {
		message += " (request " + clean(id) + ")"
	}
	return &refusal{sdk.Errorf(kind, "%s: %d: %s", where, e.Actual, message), e.Actual, typ}
}

// said is the message in the body of an error, and Neutron's type for it.
// Every service has a shape of its own: {"error": {"message": ...}},
// {"NeutronError": {"type": ..., "message": ...}}, {"itemNotFound":
// {"message": ...}}; Glance gives a page of HTML, which is left out.
func said(body []byte) (message, typ string) {
	var outer map[string]json.RawMessage
	if json.Unmarshal(body, &outer) != nil {
		return "", ""
	}
	for _, raw := range outer {
		var in struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		}
		if json.Unmarshal(raw, &in) == nil && in.Message != "" {
			return clean(in.Message), in.Type
		}
	}
	for _, k := range []string{"message", "faultstring"} { // Octavia, Designate
		var m string
		if json.Unmarshal(outer[k], &m) == nil && m != "" {
			return clean(m), ""
		}
	}
	return "", ""
}

// clean makes one line of bounded length of what a cloud wrote, without
// characters that would act on a terminal.
func clean(text string) string {
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r <= ' ' || r == 0x7f || r >= 0x80 && r < 0xa0 }), " ")
	if len(text) > maxSaid {
		text = strings.ToValidUTF8(text[:maxSaid], "") + "..."
	}
	return text
}
