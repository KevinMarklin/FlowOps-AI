package channels

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"flowops-ai/internal/security"
)

var (
	mailLookup               = net.DefaultResolver.LookupIPAddr
	allowLoopbackMailForTest = false
)

func rejectChannelRedirect(*http.Request, []*http.Request) error {
	return errors.New("channel redirects are disabled")
}

// The deadline covers greetings and all protocol commands, not only TCP/TLS setup.
// Cancellation closes the connection to interrupt net/smtp and IMAP reads.
func dialMail(ctx context.Context, address string) (net.Conn, func(), error) {
	return dialMailSession(ctx, address, 30*time.Second)
}

func dialIMAP(ctx context.Context, address string) (net.Conn, func(), error) {
	// A mailbox poll may process many messages. Bound each I/O command rather
	// than expiring the connection while model/storage work is being performed.
	return dialMailSession(ctx, address, 0)
}

func resolvePublicMailIPs(ctx context.Context, host string) ([]net.IPAddr, error) {
	if strings.TrimSpace(host) == "" || strings.ContainsAny(host, "\r\n\x00 ") {
		return nil, errors.New("mail host is not permitted")
	}
	ips, err := mailLookup(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, errors.New("mail host resolution failed")
	}
	// Reject mixed DNS responses too; never connect to loopback, private,
	// link-local/metadata, or CGNAT addresses.
	for _, ip := range ips {
		addr, ok := netip.AddrFromSlice(ip.IP)
		if !ok || ip.Zone != "" {
			return nil, errors.New("mail destination is not permitted")
		}
		if !security.IsPublicIP(addr) && !(allowLoopbackMailForTest && addr.Unmap().IsLoopback()) {
			return nil, errors.New("mail destination is not permitted")
		}
	}
	return ips, nil
}

func dialMailSession(ctx context.Context, address string, lifetime time.Duration) (net.Conn, func(), error) {
	var cancel context.CancelFunc
	if lifetime > 0 {
		ctx, cancel = context.WithTimeout(ctx, lifetime)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil || host == "" || port == "" {
		cancel()
		return nil, nil, errors.New("mail address must include host and port")
	}
	ips, err := resolvePublicMailIPs(ctx, host)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	netDialer := &net.Dialer{Timeout: 15 * time.Second}
	var tcpConn net.Conn
	for _, ip := range ips {
		tcpConn, err = netDialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.IP.String(), port))
		if err == nil {
			break
		}
	}
	if err != nil || tcpConn == nil {
		cancel()
		return nil, nil, errors.New("mail connection failed")
	}
	tlsConn := tls.Client(tcpConn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		tcpConn.Close()
		cancel()
		return nil, nil, errors.New("mail connection failed")
	}
	conn := net.Conn(tlsConn)
	deadline := time.Now().Add(30 * time.Second)
	if outer, ok := ctx.Deadline(); ok && outer.Before(deadline) {
		deadline = outer
	}
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		cancel()
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	cleanup := func() { stop(); cancel(); conn.Close() }
	return conn, cleanup, nil
}
