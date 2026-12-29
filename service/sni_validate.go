package service

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// SniSettings is the SNI section of the settings table, as the page sees it.
type SniSettings struct {
	Enabled       bool   `json:"enabled"`
	ListenPort    int    `json:"listenPort"`
	DefaultTarget string `json:"defaultTarget"`
	ProxyProtocol bool   `json:"proxyProtocol"`
}

// normalizeTarget checks a route target and returns it the way nginx wants
// it written: host:port with the host an IP literal. An empty host means
// loopback, so ":35004" and "127.0.0.1:35004" are the same target.
func normalizeTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("target is empty")
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return "", errors.New("target must be written as host:port (write IPv6 addresses as [addr]:port)")
	}
	if host == "" {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if ip == nil {
		// A name would need a resolver in the stream block; v1 keeps to
		// literals. net.ParseIP takes no zone id either, so a link-local
		// address spelled [fe80::1%eth0]:443 is refused here as well.
		return "", fmt.Errorf("target host %q is not an IP address", host)
	}
	// Store the literal the way net.IP.String() writes it, so two spellings
	// of one address compare equal in the table: [::ffff:127.0.0.1]:8443 is
	// 127.0.0.1:8443 and [0:0:0:0:0:0:0:1]:443 is [::1]:443.
	host = ip.String()
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("target port %q is not in 1-65535", port)
	}
	// nginx parses a variable proxy_pass at run time with ngx_atoi, which only
	// accepts plain digits, and nginx -t never sees the value: store the port
	// canonically or the route dies silently. Atoi lets "+443" and "0443"
	// through, so the raw string must not be written back.
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}

// loopbackPort reports the port of a loopback target, in any of the spellings
// normalizeTarget accepts (":8443", "[::1]:443", " 127.0.0.1:35004 "). Only a
// loopback target can be checked against the panel's own inbounds and listen
// port.
func loopbackPort(target string) (int, bool) {
	target, err := normalizeTarget(target)
	if err != nil {
		return 0, false
	}
	// normalizeTarget has already checked both: the host is an IP literal and
	// the port a plain number in 1-65535.
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return 0, false
	}
	return n, net.ParseIP(host).IsLoopback()
}

// validServerName checks an SNI value: a host name, no wildcard -- nginx's
// map matches the name exactly. Callers pass the name lower-cased.
func validServerName(name string) error {
	if name == "" {
		return errors.New("server name is empty")
	}
	if len(name) > 253 {
		return errors.New("server name is longer than 253 characters")
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 {
			return errors.New("server name has an empty or over-long label")
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return errors.New("a server name label may not start or end with a hyphen")
		}
		for _, c := range label {
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return errors.New("server name may only contain a-z, 0-9, - and .")
			}
		}
	}
	return nil
}
