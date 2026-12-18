package userconfig

import (
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var (
	gatewayHost  = regexp.MustCompile(`^[a-z0-9]+\.execute-api\.([a-z0-9-]+)\.amazonaws\.com$`)
	gatewayStage = regexp.MustCompile(`^/[A-Za-z0-9_-]{1,128}/?$`)
)

// ParseAddress reads a Beacon address: an API Gateway stage, whose requests are
// signed for region, or a loopback origin for local tests, where region is
// empty. Errors read on from the name of the setting, and never repeat the
// address, which could hold a password.
func ParseAddress(raw string) (origin, region string, err error) {
	if !strings.HasPrefix(raw, "https://") {
		if origin, err = ParseLoopback(raw); err != nil {
			err = errors.New("must be an HTTPS execute-api stage URL, or an HTTP origin on 127.0.0.1 with an explicit port")
		}
		return origin, "", err
	}
	u, err := url.Parse(raw)
	if err == nil && u.User == nil && u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" &&
		gatewayStage.MatchString(u.Path) {
		if host := gatewayHost.FindStringSubmatch(u.Host); host != nil {
			return strings.TrimSuffix(raw, "/"), host[1], nil
		}
	}
	return "", "", errors.New("must be an HTTPS execute-api stage URL")
}

// ParseLoopback reads an address that only a local test Beacon can have.
func ParseLoopback(raw string) (origin string, err error) {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1" && u.User == nil &&
		(u.Path == "" || u.Path == "/") && u.RawPath == "" && !u.ForceQuery &&
		u.RawQuery == "" && u.Fragment == "" && u.RawFragment == "" {
		port, err := strconv.Atoi(u.Port())
		if err == nil && port >= 1 && port <= 65535 {
			return "http://" + u.Host, nil
		}
	}
	return "", errors.New("must be an HTTP origin on 127.0.0.1 with an explicit port")
}
