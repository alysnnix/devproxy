package dns

import (
	"testing"
	"time"

	mdns "github.com/miekg/dns"
)

func startTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	s := New("127.0.0.1:0") // random port
	go s.ListenAndServe()

	var addr string
	for i := 0; i < 100; i++ {
		addr = s.Addr()
		if addr != "127.0.0.1:0" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if addr == "127.0.0.1:0" {
		t.Fatal("DNS server did not start in time")
	}

	t.Cleanup(func() { s.Shutdown() })
	return s, addr
}

func query(addr, name string, qtype uint16) (*mdns.Msg, error) {
	c := new(mdns.Client)
	c.Timeout = 2 * time.Second
	m := new(mdns.Msg)
	m.SetQuestion(mdns.Fqdn(name), qtype)
	r, _, err := c.Exchange(m, addr)
	return r, err
}

func TestRegisteredProjectReturnsIP(t *testing.T) {
	s, addr := startTestServer(t)
	s.Register("sapron", "127.42.7.1")

	r, err := query(addr, "sapron.localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(r.Answer))
	}
	a := r.Answer[0].(*mdns.A)
	if a.A.String() != "127.42.7.1" {
		t.Errorf("expected 127.42.7.1, got %s", a.A.String())
	}
	if a.Hdr.Ttl != 0 {
		t.Errorf("expected TTL 0, got %d", a.Hdr.Ttl)
	}
}

func TestUnknownProjectReturnsNXDOMAIN(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "unknown.localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rcode != mdns.RcodeNameError {
		t.Errorf("expected NXDOMAIN, got %d", r.Rcode)
	}
}

func TestBareLocalhostReturnsLoopback(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(r.Answer))
	}
	a := r.Answer[0].(*mdns.A)
	if a.A.String() != "127.0.0.1" {
		t.Errorf("expected 127.0.0.1, got %s", a.A.String())
	}
}

func TestBareLocalhostAAAA(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "localhost", mdns.TypeAAAA)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(r.Answer))
	}
	aaaa := r.Answer[0].(*mdns.AAAA)
	if aaaa.AAAA.String() != "::1" {
		t.Errorf("expected ::1, got %s", aaaa.AAAA.String())
	}
}

func TestProjectAAAAReturnsNoError(t *testing.T) {
	s, addr := startTestServer(t)
	s.Register("sapron", "127.42.7.1")

	r, err := query(addr, "sapron.localhost", mdns.TypeAAAA)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rcode != mdns.RcodeSuccess {
		t.Errorf("expected NOERROR, got %d", r.Rcode)
	}
	if len(r.Answer) != 0 {
		t.Errorf("expected empty answer for AAAA, got %d", len(r.Answer))
	}
}

func TestNonLocalhostReturnsRefused(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "example.com", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rcode != mdns.RcodeRefused {
		t.Errorf("expected REFUSED, got %d", r.Rcode)
	}
}

func TestHealthCheckReturnsLoopback(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "devproxy-health.localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(r.Answer))
	}
	a := r.Answer[0].(*mdns.A)
	if a.A.String() != "127.0.0.1" {
		t.Errorf("expected 127.0.0.1, got %s", a.A.String())
	}
}

func TestUnregisterRemovesProject(t *testing.T) {
	s, addr := startTestServer(t)
	s.Register("sapron", "127.42.7.1")
	s.Unregister("sapron")

	r, err := query(addr, "sapron.localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rcode != mdns.RcodeNameError {
		t.Errorf("expected NXDOMAIN after unregister, got %d", r.Rcode)
	}
}
