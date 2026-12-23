package pgconn

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	sslRequestCode     = 80877103
	defaultDialTimeout = 30 * time.Second
)

var socketDirs = []string{"/tmp", "/var/run/postgresql"}

func (c Config) Dial(ctx context.Context) (net.Conn, error) {
	timeout := defaultDialTimeout
	if v := c.params["connect_timeout"]; v != "" {
		seconds, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("connect_timeout %q is not a number", v)
		}
		if seconds > 0 {
			timeout = time.Duration(seconds) * time.Second
		}
	}
	hosts, err := c.hosts()
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, h := range hosts {
		conn, err := c.dialHost(ctx, h, timeout)
		if err == nil {
			return conn, nil
		}
		errs = append(errs, fmt.Errorf("%s:%s: %w", h.label(), h.port, err))
	}
	return nil, errors.Join(errs...)
}

func (c Config) dialHost(ctx context.Context, h host, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	network, address := h.endpoint()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil || network == "unix" {
		return conn, err
	}
	secured, err := c.secure(ctx, conn, h)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return secured, nil
}

func (h host) endpoint() (network, address string) {
	socket := ".s.PGSQL." + h.port
	switch {
	case h.addr != "":
		return "tcp", net.JoinHostPort(h.addr, h.port)
	case strings.HasPrefix(h.name, "/"):
		return "unix", filepath.Join(h.name, socket)
	case h.name != "":
		return "tcp", net.JoinHostPort(h.name, h.port)
	}
	for _, dir := range socketDirs {
		path := filepath.Join(dir, socket)
		if _, err := os.Stat(path); err == nil {
			return "unix", path
		}
	}
	return "tcp", net.JoinHostPort("localhost", h.port)
}

func (c Config) secure(ctx context.Context, conn net.Conn, h host) (net.Conn, error) {
	mode := c.params["sslmode"]
	switch mode {
	case "disable", "allow":
		return conn, nil
	case "prefer", "require", "verify-ca", "verify-full":
	default:
		return nil, fmt.Errorf("unknown sslmode %q", mode)
	}
	config, err := c.tlsConfig(mode, h)
	if err != nil {
		return nil, err
	}

	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return nil, err
		}
	}
	request := binary.BigEndian.AppendUint32(nil, 8)
	request = binary.BigEndian.AppendUint32(request, sslRequestCode)
	if _, err := conn.Write(request); err != nil {
		return nil, err
	}
	// Exactly one byte: anything sent before the handshake would not be protected by it.
	var answer [1]byte
	if _, err := conn.Read(answer[:]); err != nil {
		return nil, fmt.Errorf("asking for TLS: %w", err)
	}
	switch {
	case answer[0] == 'S':
		tlsConn := tls.Client(conn, config)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		conn = tlsConn
	case answer[0] == 'N' && mode == "prefer":
	case answer[0] == 'N':
		return nil, fmt.Errorf("the server does not support TLS, but sslmode is %s", mode)
	default:
		return nil, errors.New("unexpected answer to the TLS request")
	}
	return conn, conn.SetDeadline(time.Time{})
}

func (c Config) tlsConfig(mode string, h host) (*tls.Config, error) {
	for _, param := range []string{"sslcrl", "sslcrldir"} {
		if c.params[param] != "" {
			return nil, fmt.Errorf("%s is not supported", param)
		}
	}

	config := &tls.Config{MinVersion: tls.VersionTLS12}
	for param, field := range map[string]*uint16{
		"ssl_min_protocol_version": &config.MinVersion,
		"ssl_max_protocol_version": &config.MaxVersion,
	} {
		if v := c.params[param]; v != "" {
			version, ok := tlsVersions[strings.ToLower(v)]
			if !ok {
				return nil, fmt.Errorf("unknown %s %q", param, v)
			}
			*field = version
		}
	}
	if c.params["sslsni"] != "0" {
		config.ServerName = h.name // crypto/tls leaves IP addresses out of the handshake itself
	}
	if err := c.addClientCert(config); err != nil {
		return nil, err
	}
	return config, c.addVerification(config, mode, h)
}

var tlsVersions = map[string]uint16{
	"tlsv1": tls.VersionTLS10, "tlsv1.1": tls.VersionTLS11, "tlsv1.2": tls.VersionTLS12, "tlsv1.3": tls.VersionTLS13,
}

func (c Config) addVerification(config *tls.Config, mode string, h host) error {
	rootPath := c.params["sslrootcert"]
	if rootPath == "" {
		rootPath = filepath.Join(c.home, ".postgresql", "root.crt")
	}

	var roots *x509.CertPool // nil means the system's roots
	if rootPath != "system" {
		pem, err := os.ReadFile(rootPath)
		switch {
		case err == nil:
			roots = x509.NewCertPool()
			if !roots.AppendCertsFromPEM(pem) {
				return fmt.Errorf("no certificates in %s", rootPath)
			}
			if mode == "require" {
				mode = "verify-ca" // libpq does this when a root certificate exists
			}
		case mode == "verify-ca" || mode == "verify-full":
			return fmt.Errorf("sslmode %s needs a root certificate: %w", mode, err)
		}
	}

	// Like libpq, prefer and require do not verify. The verify modes do it below, because verify-ca skips the host name.
	config.InsecureSkipVerify = true
	if mode != "verify-ca" && mode != "verify-full" {
		return nil
	}
	name := ""
	if mode == "verify-full" {
		if h.name == "" {
			return errors.New("sslmode verify-full needs a host name")
		}
		name = h.name
	}
	config.VerifyConnection = func(state tls.ConnectionState) error {
		intermediates := x509.NewCertPool()
		for _, cert := range state.PeerCertificates[1:] {
			intermediates.AddCert(cert)
		}
		_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{
			Roots: roots, Intermediates: intermediates, DNSName: name,
		})
		return err
	}
	return nil
}

func (c Config) addClientCert(config *tls.Config) error {
	certPath, keyPath := c.params["sslcert"], c.params["sslkey"]
	if certPath == "" {
		certPath = filepath.Join(c.home, ".postgresql", "postgresql.crt")
		if _, err := os.Stat(certPath); err != nil {
			return nil
		}
	}
	if keyPath == "" {
		keyPath = filepath.Join(c.home, ".postgresql", "postgresql.key")
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return fmt.Errorf("client certificate: %w", err)
	}
	config.Certificates = []tls.Certificate{cert}
	return nil
}
