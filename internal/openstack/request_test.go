package openstack

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
	"unicode"
)

const networks = "GET /network/v2.0/networks"

// now asks for no pause, so that a test does not wait.
var now = map[string]string{"Retry-After": "0"}

// A GET is sent again after the statuses that pass, and anything else only
// after 429.
func TestRetry(t *testing.T) {
	f := newFake(t)
	f.add("network/networks", obj("n1", "web"))
	f.replies[networks] = []reply{{status: 429, header: now}, {status: 502, header: now}, {status: 503, header: now}, {status: 504, header: now}}
	s := f.session(t)
	if o, err := s.find(t.Context(), "network", "web"); err != nil || o == nil {
		t.Fatalf("%v, %v", o, err)
	}
	if len(f.asked) != 5 {
		t.Errorf("asked %d times, want 5", len(f.asked))
	}

	const post = "POST /network/v2.0/networks"
	f.asked, f.replies[post] = nil, []reply{{status: 429, header: now}, {status: 503, header: now}}
	_, err := s.do(t.Context(), http.MethodPost, "network", "networks", map[string]any{}, nil)
	failsWith(t, err, "openstack", "503: Service Unavailable")
	if len(f.asked) != 2 {
		t.Errorf("a POST was asked %d times, want 2: %v", len(f.asked), f.asked)
	}

	for range maxRetries + 5 {
		f.replies[networks] = append(f.replies[networks], reply{status: 503, header: now})
	}
	f.asked = nil
	_, err = s.find(t.Context(), "network", "web")
	failsWith(t, err, "openstack", "503")
	if len(f.asked) != maxRetries+1 {
		t.Errorf("asked %d times, want %d", len(f.asked), maxRetries+1)
	}
}

// A pause that would end after the deadline is not begun, and a run that is
// cancelled does not wait for its end.
func TestRetryAndDeadline(t *testing.T) {
	f := newFake(t)
	s := f.session(t)
	if _, err := s.find(t.Context(), "network", "x"); err != nil {
		t.Fatal(err)
	}
	hour := map[string]string{"Retry-After": "3600"}
	f.replies[networks] = []reply{{status: 503, body: `{"message": "busy"}`, header: hour}, {status: 503, header: hour}}
	start := time.Now()
	c, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	_, err := s.find(c, "network", "x")
	failsWith(t, err, "openstack", "busy")
	c, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err = s.find(c, "network", "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("it waited %s", d)
	}
}

func TestWait(t *testing.T) {
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		after string
		n     uint
		want  time.Duration
	}{
		{"", 1, 500 * time.Millisecond},
		{"", 3, 2 * time.Second},
		{"", 100, 30 * time.Second},
		{"7", 1, 7 * time.Second},
		{"-7", 1, 500 * time.Millisecond},
		{"soon", 1, 500 * time.Millisecond},
		{"Mon, 28 Dec 2026 12:00:10 GMT", 1, 10 * time.Second},
		{"Mon, 28 Dec 2026 11:00:00 GMT", 1, 0},
	} {
		if got := wait(c.after, c.n, at); got != c.want {
			t.Errorf("wait(%q, %d) = %s, want %s", c.after, c.n, got, c.want)
		}
	}
}

// The kinds of section 6 of the specification, from what each service says.
func TestErrorKinds(t *testing.T) {
	id := map[string]string{"X-Openstack-Request-Id": "req-42"}
	for _, c := range []struct {
		status    int
		body      string
		kind, say string
	}{
		{403, `{"forbidden": {"code": 403, "message": "Quota exceeded for cores: Requested 8, but already used 8 of 10 cores"}}`, "quota", "cores"},
		{409, `{"NeutronError": {"type": "OverQuota", "message": "Exceeded for resources: ['network'].", "detail": ""}}`, "quota", "network"},
		{413, `{"overLimit": {"code": 413, "message": "VolumeLimitExceeded"}}`, "quota", "VolumeLimitExceeded"},
		{403, `{"error": {"code": 403, "message": "You are not authorized"}}`, "forbidden", "not authorized"},
		{409, `{"NeutronError": {"type": "NetworkInUse", "message": "in use", "detail": ""}}`, "precondition", "in use"},
		{412, `{"NeutronError": {"type": "RevisionNumberConstraintFailed", "message": "Constrained", "detail": ""}}`, "concurrent_modification", "Constrained"},
		{404, ``, "not_found", "Not Found"},
		{500, "<html>\x1b[31mno</html>", "openstack", "500: Internal Server Error"},
		{400, `{"faultstring": "Bad\n\u001b[31m thing"}`, "openstack", "Bad [31m thing"},
	} {
		f := newFake(t)
		f.replies["DELETE /network/v2.0/networks/n1"] = []reply{{status: c.status, body: c.body, header: id}}
		_, err := f.session(t).do(t.Context(), http.MethodDelete, "network", "networks/n1", nil, nil)
		failsWith(t, err, c.kind, c.say, "req-42", "DELETE network /networks/n1")
		if status(err) != c.status {
			t.Errorf("status %d, want %d", status(err), c.status)
		}
	}
	if status(errors.New("x")) != 0 {
		t.Error("an error that is no refusal has a status")
	}
}

// Answers that are not what they should be.
func TestOddAnswers(t *testing.T) {
	for body, say := range map[string]string{
		`<html>`:                 "not the JSON expected",
		`{}`:                     "no networks",
		`{"networks": {"a": 1}}`: "networks:",
		`{"networks": [], "networks_links": [{"rel": "next", "href": "http://x/"}]}`: "no marker",
		`{"networks": [], "networks_links": 3}`:                                      "networks_links",
		`{"networks": [], "next": 3}`:                                                "next",
		`{"networks": ["` + strings.Repeat("x", maxAnswer) + `"]}`:                   "longer than",
	} {
		f := newFake(t)
		f.replies[networks] = []reply{{status: 200, body: body}}
		_, err := f.session(t).find(t.Context(), "network", "web")
		failsWith(t, err, "openstack", say)
	}
	f := newFake(t)
	id := "0123456789abcdef0123456789abcdef"
	f.replies[networks+"/"+id] = []reply{{status: 200, body: `{}`}}
	_, err := f.session(t).find(t.Context(), "network", id)
	failsWith(t, err, "openstack", "no network")
}

// A cloud that always has one more page does not hang the run.
func TestEndlessPages(t *testing.T) {
	f := newFake(t)
	f.pages = 1
	for range maxPages + 1 {
		f.add("network/networks", obj("n", "web"))
	}
	_, err := f.session(t).find(t.Context(), "network", "web")
	failsWith(t, err, "openstack", "more than 1000 pages")
}

// Whatever a cloud writes in an error, the message is one line, short, and
// acts on no terminal.
func FuzzSaid(f *testing.F) {
	f.Add([]byte(`{"NeutronError": {"type": "OverQuota", "message": "x"}}`))
	f.Add([]byte(`{"faultstring": "a\u001b[2J"}`))
	f.Add([]byte(`{"message": ["x"]}`))
	f.Add([]byte(`<html>`))
	f.Fuzz(func(t *testing.T, body []byte) {
		m, _ := said(body)
		if len(m) > maxSaid+3 || strings.ContainsFunc(m, unicode.IsControl) {
			t.Errorf("%q", m)
		}
	})
}
