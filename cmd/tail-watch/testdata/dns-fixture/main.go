// Command dns-fixture is a UDP DNS responder for the live stack. It re-reads
// its zone file on every query.
package main

import (
	"errors"
	"flag"
	"log"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	listenSeconds = 30
	listenGap     = time.Second
)

func main() {
	listen := flag.String("listen", ":53", "UDP address to serve")
	zone := flag.String("zone", "", "path to a zone file of '<name> <A|AAAA> <ip>' lines")
	flag.Parse()
	if *zone == "" {
		log.Fatal("dns-fixture: -zone is required")
	}
	addr, err := net.ResolveUDPAddr("udp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	conn, err := listenUDP(addr)
	if err != nil {
		log.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			log.Printf("dns-fixture: close: %v", err)
		}
	}()
	log.Printf("dns-fixture listening on %s, zone %s", conn.LocalAddr(), *zone)
	buf := make([]byte, 4096)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			log.Printf("dns-fixture: read: %v", err)
			continue
		}
		resp, err := answer(buf[:n], *zone)
		if err != nil {
			log.Printf("dns-fixture: query from %s: %v", from, err)
			continue
		}
		if _, werr := conn.WriteToUDP(resp, from); werr != nil {
			log.Printf("dns-fixture: write to %s: %v", from, werr)
		}
	}
}

func listenUDP(addr *net.UDPAddr) (*net.UDPConn, error) {
	deadline := time.Now().Add(listenSeconds * listenGap)
	var last error
	for {
		conn, err := net.ListenUDP("udp", addr)
		if err == nil {
			return conn, nil
		}
		last = err
		if !time.Now().Before(deadline) {
			return nil, last
		}
		time.Sleep(listenGap)
	}
}

type zoneRec struct {
	name string
	typ  dnsmessage.Type
	ip   netip.Addr
}

func loadZone(path string) ([]zoneRec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []zoneRec
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rec, ok := parseZoneLine(line)
		if !ok {
			log.Printf("dns-fixture: skip invalid zone line %q", line)
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}

func parseZoneLine(line string) (zoneRec, bool) {
	fields := strings.Fields(line)
	if len(fields) != 3 {
		return zoneRec{}, false
	}
	var typ dnsmessage.Type
	switch strings.ToUpper(fields[1]) {
	case "A":
		typ = dnsmessage.TypeA
	case "AAAA":
		typ = dnsmessage.TypeAAAA
	default:
		return zoneRec{}, false
	}
	ip, err := netip.ParseAddr(fields[2])
	if err != nil {
		return zoneRec{}, false
	}
	return zoneRec{name: strings.TrimSuffix(strings.ToLower(fields[0]), "."), typ: typ, ip: ip}, true
}

func answer(pkt []byte, zonePath string) ([]byte, error) {
	var req dnsmessage.Message
	if err := req.Unpack(pkt); err != nil {
		return nil, err
	}
	if len(req.Questions) != 1 {
		return nil, errOneQuestion
	}
	q := req.Questions[0]
	recs, zerr := loadZone(zonePath)
	if zerr != nil {
		log.Printf("dns-fixture: zone: %v", zerr)
	}
	var msg dnsmessage.Message
	msg.Header.ID = req.ID
	msg.Header.Response = true
	msg.Header.Authoritative = true
	msg.Header.RecursionAvailable = true
	msg.Questions = []dnsmessage.Question{q}
	if zerr != nil {
		msg.RCode = dnsmessage.RCodeServerFailure
		return msg.Pack()
	}
	asked := strings.TrimSuffix(strings.ToLower(q.Name.String()), ".")
	msg.RCode, msg.Answers = zoneAnswers(q, asked, recs)
	return msg.Pack()
}

var errOneQuestion = errors.New("want one question")

func zoneAnswers(q dnsmessage.Question, asked string, recs []zoneRec) (dnsmessage.RCode, []dnsmessage.Resource) {
	present := false
	var answers []dnsmessage.Resource
	for _, rec := range recs {
		if rec.name != asked {
			continue
		}
		present = true
		if rec.typ != q.Type {
			continue
		}
		if res, ok := zoneResource(q.Name, rec); ok {
			answers = append(answers, res)
		}
	}
	if !present {
		return dnsmessage.RCodeNameError, nil
	}
	return dnsmessage.RCodeSuccess, answers
}

func zoneResource(name dnsmessage.Name, rec zoneRec) (dnsmessage.Resource, bool) {
	var res dnsmessage.Resource
	res.Header.Name = name
	res.Header.Type = rec.typ
	res.Header.Class = dnsmessage.ClassINET
	res.Header.TTL = 5
	switch {
	case rec.typ == dnsmessage.TypeA && rec.ip.Is4():
		res.Body = &dnsmessage.AResource{A: rec.ip.As4()}
	case rec.typ == dnsmessage.TypeAAAA && rec.ip.Is6():
		res.Body = &dnsmessage.AAAAResource{AAAA: rec.ip.As16()}
	default:
		return dnsmessage.Resource{}, false
	}
	return res, true
}
