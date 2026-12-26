package security

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path"
	"strings"
	"syscall"
	"time"
)

var (
	ErrUnsafePath  = errors.New("unsafe relative path")
	ErrSSRFBlocked = errors.New("outbound connection blocked by SSRF policy")
)

var (
	cgnatPrefix     = netip.MustParsePrefix("100.64.0.0/10")
	benchPrefix     = netip.MustParsePrefix("198.18.0.0/15")
	rfc1918Prefixes = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
	}
	ulaPrefix = netip.MustParsePrefix("fc00::/7")
)

// SafeRelPath validates a relative POSIX-style path, blocking empty inputs,
// control characters, backslashes, leading slashes, ".", "..", and leading "-".
func SafeRelPath(p string) (string, error) {
	if p == "" {
		return "", ErrUnsafePath
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < 0x20 || c == 0x7f || c == '\\' {
			return "", ErrUnsafePath
		}
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return "", ErrUnsafePath
	}
	if strings.Contains(p, ":") {
		// Block Windows drive letters or alternate stream syntax.
		if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
			return "", ErrUnsafePath
		}
	}

	segs := strings.Split(p, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, "-") {
			return "", ErrUnsafePath
		}
	}

	cleaned := path.Clean(p)
	if cleaned != p || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", ErrUnsafePath
	}
	return cleaned, nil
}

// OpenRootRead safely opens rel under root using os.OpenRoot, preventing symlink escapes.
func OpenRootRead(root, rel string) (*os.File, error) {
	if strings.TrimSpace(root) == "" {
		return nil, ErrUnsafePath
	}
	cleanRel, err := SafeRelPath(rel)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()

	f, err := r.Open(cleanRel)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if fi.IsDir() {
		_ = f.Close()
		return nil, fmt.Errorf("%w: target is a directory", ErrUnsafePath)
	}
	return f, nil
}

// IsPrivateLANIP reports whether ip is a unicast RFC1918 or IPv6 ULA address suitable for LAN devices.
// Loopback, link-local/cloud-metadata, multicast, and unspecified addresses always return false.
func IsPrivateLANIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return false
	}
	if addr.Is4() {
		for _, pfx := range rfc1918Prefixes {
			if pfx.Contains(addr) {
				return true
			}
		}
		return false
	}
	return ulaPrefix.Contains(addr)
}

// SafeOutboundDialer returns a net.Dialer whose Control hook enforces SSRF IP validation.
// Loopback, unspecified, multicast, and link-local/cloud-metadata addresses are always blocked.
// When allowLAN is false, private RFC1918/ULA/CGNAT ranges are also blocked.
func SafeOutboundDialer(allowLAN bool) *net.Dialer {
	return &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, c syscall.RawConn) error {
			return ValidateDialAddress(address, allowLAN)
		},
	}
}

// ValidateDialAddress verifies that address resolves to an allowed IP literal under the SSRF policy.
func ValidateDialAddress(address string, allowLAN bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	host = strings.Trim(host, "[]")
	if i := strings.IndexByte(host, '%'); i != -1 {
		host = host[:i]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("%w: invalid address %q", ErrSSRFBlocked, host)
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return fmt.Errorf("%w: forbidden IP %s", ErrSSRFBlocked, addr)
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] >= 240 {
			// Reserved / broadcast 240.0.0.0/4.
			return fmt.Errorf("%w: reserved IP %s", ErrSSRFBlocked, addr)
		}
	}
	if !allowLAN {
		if IsPrivateLANIP(addr.AsSlice()) || cgnatPrefix.Contains(addr) || benchPrefix.Contains(addr) {
			return fmt.Errorf("%w: private LAN IP %s blocked", ErrSSRFBlocked, addr)
		}
	}
	return nil
}
