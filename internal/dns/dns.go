package dns

import (
	"log/slog"
	"net"
	"strings"
	"sync"

	mdns "github.com/miekg/dns"
)

type Server struct {
	addr     string
	server   *mdns.Server
	mu       sync.RWMutex
	records  map[string]string // project name -> IP
	realAddr string
}

func New(addr string) *Server {
	return &Server{
		addr:    addr,
		records: make(map[string]string),
	}
}

func (s *Server) Register(name, ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[name] = ip
}

func (s *Server) Unregister(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, name)
}

func (s *Server) Addr() string {
	if s.realAddr != "" {
		return s.realAddr
	}
	return s.addr
}

func (s *Server) ListenAndServe() error {
	mux := mdns.NewServeMux()
	mux.HandleFunc(".", s.handleQuery)

	pc, err := net.ListenPacket("udp", s.addr)
	if err != nil {
		return err
	}
	s.realAddr = pc.LocalAddr().String()

	s.server = &mdns.Server{
		PacketConn: pc,
		Handler:    mux,
	}
	return s.server.ActivateAndServe()
}

func (s *Server) Shutdown() {
	if s.server != nil {
		s.server.Shutdown()
	}
}

func (s *Server) handleQuery(w mdns.ResponseWriter, r *mdns.Msg) {
	m := new(mdns.Msg)
	m.SetReply(r)
	m.Authoritative = true

	if len(r.Question) == 0 {
		w.WriteMsg(m)
		return
	}

	q := r.Question[0]
	name := strings.TrimSuffix(strings.ToLower(q.Name), ".")

	// Non-.localhost queries -> REFUSED
	if !strings.HasSuffix(name, ".localhost") && name != "localhost" {
		slog.Warn("received non-.localhost query (misconfiguration?)", "name", name)
		m.Rcode = mdns.RcodeRefused
		w.WriteMsg(m)
		return
	}

	// Bare "localhost"
	if name == "localhost" {
		switch q.Qtype {
		case mdns.TypeA:
			m.Answer = append(m.Answer, &mdns.A{
				Hdr: mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 0},
				A:   net.ParseIP("127.0.0.1"),
			})
		case mdns.TypeAAAA:
			m.Answer = append(m.Answer, &mdns.AAAA{
				Hdr:  mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeAAAA, Class: mdns.ClassINET, Ttl: 0},
				AAAA: net.ParseIP("::1"),
			})
		}
		w.WriteMsg(m)
		return
	}

	// Extract project name: "sapron.localhost" -> "sapron"
	project := strings.TrimSuffix(name, ".localhost")

	// Health check
	if project == "devproxy-health" {
		if q.Qtype == mdns.TypeA {
			m.Answer = append(m.Answer, &mdns.A{
				Hdr: mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 0},
				A:   net.ParseIP("127.0.0.1"),
			})
		}
		w.WriteMsg(m)
		return
	}

	// Lookup project
	s.mu.RLock()
	ip, found := s.records[project]
	s.mu.RUnlock()

	if !found {
		m.Rcode = mdns.RcodeNameError // NXDOMAIN
		w.WriteMsg(m)
		return
	}

	switch q.Qtype {
	case mdns.TypeA:
		m.Answer = append(m.Answer, &mdns.A{
			Hdr: mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 0},
			A:   net.ParseIP(ip),
		})
	case mdns.TypeAAAA:
		// Return NOERROR with empty answer (no IPv6 for projects)
	}

	w.WriteMsg(m)
}
