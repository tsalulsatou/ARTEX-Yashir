package sandbox

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// handshakeTimeout bounds the SOCKS5 / CONNECT exchange itself, separate from
// the dial timeout: a proxy can accept the socket and then never answer.
const handshakeTimeout = 20 * time.Second

// UpstreamDialer returns a dial function that opens every connection through
// the proxy at rawURL. The egress policy resolves and checks the destination
// first, then hands the pinned IP:port to this dialer, so a chained upstream
// never re-resolves the name and the pin still holds.
//
// Only socks5:// and http:// are accepted. The local mihomo/Tor listeners the
// panel starts need no credentials; a hand-written upstream may carry them.
func UpstreamDialer(rawURL string) (func(ctx context.Context, network, addr string) (net.Conn, error), error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid upstream proxy %q: %w", rawURL, err)
	}
	host := u.Hostname()
	port := u.Port()
	if host == "" || port == "" {
		return nil, fmt.Errorf("upstream proxy %q needs host:port", rawURL)
	}
	if _, err := strconv.Atoi(port); err != nil {
		return nil, fmt.Errorf("upstream proxy %q has a non-numeric port", rawURL)
	}
	var user, pass string
	if u.User != nil {
		user = u.User.Username()
		pass, _ = u.User.Password()
	}
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks5h", "socks":
		return socks5Dialer(host, port, user, pass), nil
	case "http", "https":
		return httpConnectDialer(host, port, user, pass), nil
	default:
		return nil, fmt.Errorf("upstream proxy %q: scheme must be socks5 or http", rawURL)
	}
}

// socks5Dialer speaks SOCKS5 CONNECT (RFC 1928) with optional username/password
// auth (RFC 1929). The destination is sent as an IP literal, never as a name.
func socks5Dialer(host, port, user, pass string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := &net.Dialer{Timeout: 15 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		if err != nil {
			return nil, fmt.Errorf("dial upstream %s:%s: %w", host, port, err)
		}
		// The handshake needs its own bound: a proxy that accepts the TCP
		// connection and then goes silent would otherwise hang the call forever
		// when the caller passed no deadline.
		deadline, ok := ctx.Deadline()
		if !ok {
			deadline = time.Now().Add(handshakeTimeout)
		}
		_ = conn.SetDeadline(deadline)
		if err := socks5Handshake(conn, addr, user, pass); err != nil {
			conn.Close()
			return nil, err
		}
		_ = conn.SetDeadline(time.Time{})
		return conn, nil
	}
}

func socks5Handshake(conn net.Conn, addr, user, pass string) error {
	methods := []byte{0x00} // no auth
	if user != "" {
		methods = append(methods, 0x02)
	}
	if _, err := conn.Write(append([]byte{0x05, byte(len(methods))}, methods...)); err != nil {
		return err
	}
	var reply [2]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return err
	}
	if reply[0] != 0x05 {
		return errors.New("upstream is not a SOCKS5 server")
	}
	switch reply[1] {
	case 0x00:
	case 0x02:
		if user == "" {
			return errors.New("upstream requires username/password auth")
		}
		req := []byte{0x01, byte(len(user))}
		req = append(req, user...)
		req = append(req, byte(len(pass)))
		req = append(req, pass...)
		if _, err := conn.Write(req); err != nil {
			return err
		}
		var auth [2]byte
		if _, err := io.ReadFull(conn, auth[:]); err != nil {
			return err
		}
		if auth[1] != 0x00 {
			return errors.New("upstream rejected the credentials")
		}
	case 0xFF:
		return errors.New("upstream accepted none of the offered auth methods")
	default:
		return fmt.Errorf("upstream chose unsupported auth method %#x", reply[1])
	}

	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return err
	}
	req := []byte{0x05, 0x01, 0x00} // CONNECT
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			req = append(req, 0x01)
			req = append(req, v4...)
		} else {
			req = append(req, 0x04)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			return errors.New("destination name too long for SOCKS5")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	if _, err := conn.Write(req); err != nil {
		return err
	}
	var head [4]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return err
	}
	if head[0] != 0x05 {
		return errors.New("upstream sent a malformed SOCKS5 reply")
	}
	if head[1] != 0x00 {
		return fmt.Errorf("upstream refused the connection (SOCKS5 code %#x)", head[1])
	}
	// Drain the bound address, whose length depends on its type.
	var skip int
	switch head[3] {
	case 0x01:
		skip = 4 + 2
	case 0x04:
		skip = 16 + 2
	case 0x03:
		var n [1]byte
		if _, err := io.ReadFull(conn, n[:]); err != nil {
			return err
		}
		skip = int(n[0]) + 2
	default:
		return fmt.Errorf("upstream sent an unknown address type %#x", head[3])
	}
	_, err = io.ReadFull(conn, make([]byte, skip))
	return err
}

// httpConnectDialer tunnels through an HTTP proxy with CONNECT.
func httpConnectDialer(host, port, user, pass string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		d := &net.Dialer{Timeout: 15 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		if err != nil {
			return nil, fmt.Errorf("dial upstream %s:%s: %w", host, port, err)
		}
		deadline, ok := ctx.Deadline()
		if !ok {
			deadline = time.Now().Add(handshakeTimeout)
		}
		_ = conn.SetDeadline(deadline)
		var sb strings.Builder
		fmt.Fprintf(&sb, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", addr, addr)
		if user != "" {
			fmt.Fprintf(&sb, "Proxy-Authorization: Basic %s\r\n", basicAuth(user, pass))
		}
		sb.WriteString("\r\n")
		if _, err := io.WriteString(conn, sb.String()); err != nil {
			conn.Close()
			return nil, err
		}
		br := newLineReader(conn)
		line, err := br.readLine()
		if err != nil {
			conn.Close()
			return nil, err
		}
		if !strings.Contains(line, " 200 ") {
			conn.Close()
			return nil, fmt.Errorf("upstream refused CONNECT: %s", strings.TrimSpace(line))
		}
		// Skip the response headers.
		for {
			l, err := br.readLine()
			if err != nil {
				conn.Close()
				return nil, err
			}
			if l == "\r\n" || l == "\n" {
				break
			}
		}
		_ = conn.SetDeadline(time.Time{})
		return &bufferedConn{Conn: conn, r: br}, nil
	}
}

func basicAuth(user, pass string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
}

// bufferedConn hands back bytes the header reader already consumed.
type bufferedConn struct {
	net.Conn
	r *lineReader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	if c.r.i < len(c.r.buf) {
		n := copy(p, c.r.buf[c.r.i:])
		c.r.i += n
		return n, nil
	}
	return c.Conn.Read(p)
}

// lineReader reads CRLF-terminated lines without bufio, so bytes past the
// headers are kept for the tunnel.
type lineReader struct {
	c   net.Conn
	buf []byte
	i   int
}

func newLineReader(c net.Conn) *lineReader { return &lineReader{c: c} }

const maxHeaderLine = 8192

func (r *lineReader) readLine() (string, error) {
	tmp := make([]byte, 512)
	for {
		if idx := bytes.IndexByte(r.buf[r.i:], '\n'); idx >= 0 {
			end := r.i + idx + 1
			line := string(r.buf[r.i:end])
			r.i = end
			return line, nil
		}
		if len(r.buf)-r.i > maxHeaderLine {
			return "", errors.New("upstream header line too long")
		}
		n, err := r.c.Read(tmp)
		if n > 0 {
			r.buf = append(r.buf, tmp[:n]...)
		}
		if err != nil {
			return "", err
		}
	}
}
