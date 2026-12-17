package v3

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type corsPolicy struct {
	origins         map[string]bool
	regexes         []*regexp.Regexp
	methods         string
	headers         string
	expose          string
	credentials     bool
	maxAge          int
	privateNetwork  bool
	wildcardMethods bool
	wildcardHeaders bool
}

func newCORSPolicy(cfg *CORS) (*corsPolicy, error) {
	p := &corsPolicy{
		origins:        map[string]bool{},
		credentials:    cfg.AllowCredentials,
		maxAge:         cfg.MaxAge,
		privateNetwork: cfg.AllowPrivateNetwork,
	}

	for _, origin := range cfg.AllowOrigins {
		origin = strings.TrimSpace(origin)
		if origin == "*" && (p.credentials || p.privateNetwork) {
			return nil, errors.New("statiq: wildcard origins cannot use credentials or private network access")
		}
		if origin != "*" && !validOrigin(origin) {
			return nil, fmt.Errorf("statiq: invalid CORS origin %q", origin)
		}
		p.origins[origin] = true
	}
	for _, expr := range cfg.AllowOriginRegex {
		expr = strings.TrimSpace(expr)
		if expr == "" {
			continue
		}
		// Anchored on purpose: an unanchored pattern such as "example.com"
		// would also accept "evil-example.com.attacker.test".
		re, err := regexp.Compile("^(?:" + expr + ")$")
		if err != nil {
			return nil, fmt.Errorf("statiq: cors.allowOriginRegex %q: %w", expr, err)
		}
		p.regexes = append(p.regexes, re)
	}
	if len(p.origins) == 0 && len(p.regexes) == 0 {
		return nil, errors.New("statiq: cors needs allowOrigins or allowOriginRegex")
	}

	if p.maxAge < 0 {
		return nil, errors.New("statiq: cors.maxAge must not be negative")
	}
	methods := cfg.AllowMethods
	if len(methods) == 0 {
		methods = []string{http.MethodGet, http.MethodHead, http.MethodOptions}
	}
	clean := make([]string, 0, len(methods))
	for _, m := range methods {
		m = strings.ToUpper(strings.TrimSpace(m))
		if m == "" {
			continue
		}
		if m == "*" {
			p.wildcardMethods = true
			continue
		}
		if !supportedMethod(m) {
			return nil, fmt.Errorf("statiq: unsupported CORS method %q", m)
		}
		clean = append(clean, m)
	}
	p.methods = strings.Join(clean, ", ")

	headers := make([]string, 0, len(cfg.AllowHeaders))
	for _, name := range cfg.AllowHeaders {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if name == "*" {
			p.wildcardHeaders = true
			continue
		}
		if !validToken(name) {
			return nil, errors.New("statiq: invalid CORS header name")
		}
		headers = append(headers, name)
	}
	p.headers = strings.Join(headers, ", ")
	for _, name := range cfg.ExposeHeaders {
		if !validToken(name) {
			return nil, errors.New("statiq: invalid CORS exposed header name")
		}
	}
	p.expose = strings.Join(cfg.ExposeHeaders, ", ")

	return p, nil
}

// preflight answers a CORS preflight itself. Without this, the request would
// reach the file server, which has no file at that path, and the browser would
// see a 404 with no Access-Control-Allow-* headers.
func (p *corsPolicy) preflight(rw http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodOptions {
		return false
	}
	header := rw.Header()
	addVary(header, "Access-Control-Request-Method")
	addVary(header, "Access-Control-Request-Headers")
	addVary(header, "Access-Control-Request-Private-Network")
	requested := req.Header.Values("Access-Control-Request-Method")
	origins := req.Header.Values("Origin")
	if len(origins) == 0 || len(requested) == 0 {
		return false
	}
	asked := strings.Join(req.Header.Values("Access-Control-Request-Headers"), ",")
	if len(origins) == 1 && len(requested) == 1 && supportedMethod(requested[0]) {
		private := req.Header.Get("Access-Control-Request-Private-Network") == "true"
		methodAllowed := p.wildcardMethods || inList(p.methods, requested[0])
		if value, ok := p.match(origins[0]); ok && methodAllowed && p.allowsHeaders(asked) && (!private || p.privateNetwork) {
			p.setOrigin(header, value)
			if p.wildcardMethods {
				header.Set("Access-Control-Allow-Methods", requested[0])
			} else {
				header.Set("Access-Control-Allow-Methods", p.methods)
			}
			if p.wildcardHeaders && asked != "" {
				header.Set("Access-Control-Allow-Headers", asked)
			} else if p.headers != "" {
				header.Set("Access-Control-Allow-Headers", p.headers)
			}
			if p.maxAge > 0 {
				header.Set("Access-Control-Max-Age", strconv.Itoa(p.maxAge))
			}
			if private {
				header.Set("Access-Control-Allow-Private-Network", "true")
			}
		}
	}
	rw.WriteHeader(http.StatusNoContent)
	return true
}

func (p *corsPolicy) allowsHeaders(asked string) bool {
	if asked == "" {
		return true
	}
	for _, raw := range strings.Split(asked, ",") {
		name := strings.TrimSpace(raw)
		if !validToken(name) || (!p.wildcardHeaders && !inList(p.headers, name)) {
			return false
		}
	}
	return true
}

func inList(list, item string) bool {
	for _, name := range strings.Split(list, ", ") {
		if strings.EqualFold(name, item) {
			return true
		}
	}
	return false
}

func validToken(s string) bool {
	return s != "" && strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789!#$%&'*+-.^_`|~") == ""
}

func supportedMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func validOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Hostname() != "" && u.User == nil && origin == u.Scheme+"://"+u.Host
}

func (p *corsPolicy) setOrigin(header http.Header, value string) {
	header.Set("Access-Control-Allow-Origin", value)
	if p.credentials {
		header.Set("Access-Control-Allow-Credentials", "true")
	}
}

func (p *corsPolicy) decorate(header http.Header, req *http.Request) {
	origins := req.Header.Values("Origin")
	if len(origins) != 1 || !supportedMethod(req.Method) {
		return
	}
	if value, ok := p.match(origins[0]); ok {
		p.setOrigin(header, value)
		if p.expose != "" {
			header.Set("Access-Control-Expose-Headers", p.expose)
		}
	}
}

func (p *corsPolicy) match(origin string) (string, bool) {
	if p.origins["*"] && origin == "null" {
		return "*", true
	}
	if !validOrigin(origin) {
		return "", false
	}
	if p.origins["*"] {
		return "*", true
	}
	if p.origins[origin] {
		return origin, true
	}
	for _, re := range p.regexes {
		if re.MatchString(origin) {
			return origin, true
		}
	}
	return "", false
}

func addVary(header http.Header, value string) {
	for _, existing := range header.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), value) {
				return
			}
		}
	}
	header.Add("Vary", value)
}
