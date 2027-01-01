package gateway

import (
	"errors"
	"net"
	"net/netip"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

const dnsPort = 53

// serveDNS answers every name with the gateway's own address. Docker resolves the
// names of our own containers before a query gets here.
func serveDNS(conn net.PacketConn, rec *recorder) error {
	buf := make([]byte, 4096)
	for {
		n, from, err := conn.ReadFrom(buf)
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil {
			return err
		}
		self, err := addressFacing(from)
		if err != nil {
			continue
		}
		reply, name := answer(buf[:n], self)
		if reply == nil {
			continue
		}
		if name != "" {
			rec.lookup(name)
		}
		conn.WriteTo(reply, from)
	}
}

// answer returns nil for anything that is not a query. The name is set only for
// address lookups.
func answer(query []byte, self netip.Addr) (reply []byte, name string) {
	var m dnsmessage.Message
	if m.Unpack(query) != nil || m.Response || len(m.Questions) != 1 {
		return nil, ""
	}
	q := m.Questions[0]
	m.Response, m.RecursionAvailable = true, true
	m.Answers, m.Authorities, m.Additionals = nil, nil, nil
	if q.Type == dnsmessage.TypeA || q.Type == dnsmessage.TypeAAAA {
		name = strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))
	}
	// Other types get an empty answer, so clients fall back to the A record.
	if q.Type == dnsmessage.TypeA {
		m.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: q.Name, Class: q.Class, TTL: 1},
			Body:   &dnsmessage.AResource{A: self.As4()},
		}}
	}
	reply, err := m.Pack()
	if err != nil {
		return nil, ""
	}
	return reply, name
}

// The gateway sits on two networks. The app must get the address on the one it shares.
func addressFacing(client net.Addr) (netip.Addr, error) {
	from, err := netip.ParseAddrPort(client.String())
	if err != nil {
		return netip.Addr{}, err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return netip.Addr{}, err
	}
	for _, a := range addrs {
		p, err := netip.ParsePrefix(a.String())
		if err == nil && p.Addr().Is4() && p.Contains(from.Addr().Unmap()) {
			return p.Addr(), nil
		}
	}
	return netip.Addr{}, errors.New("no address on the client's network")
}
