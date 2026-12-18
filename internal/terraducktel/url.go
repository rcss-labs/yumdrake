package terraducktel

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// ValidateURL checks the base URL of a TerraDuckTel installation: https for any
// host, http only for a loopback host (localhost, 127.0.0.0/8, ::1); no
// userinfo, query or fragment. A path is allowed, for installs below a
// sub-path. Messages never echo the URL, which could carry userinfo.
func ValidateURL(raw string) error {
	_, err := normalizeURL(raw)
	return err
}

// normalizeURL validates raw and returns it without a trailing slash.
func normalizeURL(raw string) (string, error) {
	if strings.Contains(raw, "#") {
		return "", errors.New("terraducktel: URL must not have a fragment")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("terraducktel: URL is not valid")
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", errors.New("terraducktel: URL must be absolute and name a host")
	}
	if u.User != nil {
		return "", errors.New("terraducktel: URL must not contain a user name or password")
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("terraducktel: URL must not have a query")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return "", errors.New("terraducktel: URL must use https (http is allowed only for localhost)")
		}
	default:
		return "", errors.New("terraducktel: URL must use https")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
