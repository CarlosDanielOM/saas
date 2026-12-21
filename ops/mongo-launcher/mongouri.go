package main

// Mongo connection strings are compared by where they connect, never by credentials. Nothing here logs or
// returns any part of a URI except normalized hosts, the database name and the replica set.

import (
	"errors"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// Endpoint is the identity of a database a client connects to.
type Endpoint struct {
	Hosts      []string `json:"hosts"` // lower-case host:port, default port 27017, sorted
	Database   string   `json:"database"`
	ReplicaSet string   `json:"replicaSet"`
	TLS        bool     `json:"tls"`
	// tlsOptions: the URI names any TLS option (tls, ssl, tlsCAFile, tlsInsecure...). Never stored or compared;
	// the private-network transport refuses URIs that carry any of them.
	tlsOptions bool
	authSource string // from a URI only (targets refuse it); never stored or compared
}

func (e Endpoint) Equal(o Endpoint) bool {
	if e.Database != o.Database || e.ReplicaSet != o.ReplicaSet || e.TLS != o.TLS || len(e.Hosts) != len(o.Hosts) {
		return false
	}
	for i := range e.Hosts {
		if e.Hosts[i] != o.Hosts[i] {
			return false
		}
	}
	return true
}

// ParseMongoURI normalizes a mongodb:// URI. mongodb+srv:// is refused: its hosts cannot be checked offline.
// The database defaults to "test" like the Node and Go drivers.
func ParseMongoURI(uri string) (Endpoint, error) {
	rest, ok := strings.CutPrefix(uri, "mongodb://")
	if !ok {
		if strings.HasPrefix(strings.ToLower(uri), "mongodb+srv://") {
			return Endpoint{}, errors.New("mongodb+srv URIs are not supported")
		}
		return Endpoint{}, errors.New("not a mongodb:// URI")
	}
	return parseRest(rest, false)
}

// ParseTarget reads an operator target "host[:port][,host...]/database[?replicaSet=..&tls=true]".
// Credentials are refused and the database must be explicit.
func ParseTarget(spec string) (Endpoint, error) {
	if strings.Contains(spec, "@") {
		return Endpoint{}, errors.New("targets must not contain credentials")
	}
	return parseRest(spec, true)
}

func parseRest(rest string, needDatabase bool) (Endpoint, error) {
	var e Endpoint
	if strings.ContainsAny(rest, " \t\r\n\x00") {
		return e, errors.New("URI contains whitespace")
	}
	// Same split order as the cron supervisor's mongoName: options first, then the database path.
	main, query, _ := strings.Cut(rest, "?")
	authority, path, _ := strings.Cut(main, "/")
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	if authority == "" {
		return e, errors.New("URI has no host")
	}
	seen := map[string]bool{}
	for _, raw := range strings.Split(authority, ",") {
		host, err := normalizeHost(raw)
		if err != nil {
			return e, err
		}
		if seen[host] {
			return e, errors.New("URI repeats a host")
		}
		seen[host] = true
		e.Hosts = append(e.Hosts, host)
	}
	sort.Strings(e.Hosts)
	if path == "" {
		if needDatabase {
			return e, errors.New("target needs an explicit database")
		}
		e.Database = "test"
	} else {
		name, err := url.PathUnescape(path)
		if err != nil || name == "" || len(name) > 63 || strings.ContainsAny(name, "/\\. \"$*<>:|?\x00") {
			return e, errors.New("URI database name is invalid")
		}
		e.Database = name
	}
	var tls, ssl, rs *string
	insecure := false
	if query != "" {
		names := map[string]bool{}
		if strings.Contains(query, ";") {
			return e, errors.New("URI options must be separated by &")
		}
		for _, part := range strings.Split(query, "&") {
			if part == "" {
				continue
			}
			k, v, _ := strings.Cut(part, "=")
			key, err1 := url.QueryUnescape(k)
			val, err2 := url.QueryUnescape(v)
			if err1 != nil || err2 != nil {
				return e, errors.New("URI options are malformed")
			}
			name := strings.ToLower(key)
			if names[name] || val == "" {
				return e, errors.New("repeated or empty URI option")
			}
			names[name] = true
			switch name {
			case "authsource", "tlscafile":
				if needDatabase {
					return e, errors.New("unexpected target option")
				}
				if name == "tlscafile" {
					e.tlsOptions = true
				} else {
					e.authSource = val
				}
			default:
				return e, errors.New("unsupported URI option")
			case "replicaset":
				if rs != nil && *rs != val {
					return e, errors.New("URI repeats replicaSet")
				}
				rs = &val
			case "tls", "ssl":
				e.tlsOptions = true
				if val != "true" && val != "false" {
					return e, errors.New("URI tls option must be true or false")
				}
				p := &tls
				if strings.ToLower(key) == "ssl" {
					p = &ssl
				}
				if *p != nil && **p != val {
					return e, errors.New("URI repeats tls")
				}
				*p = &val
			case "tlsinsecure", "tlsallowinvalidcertificates", "tlsallowinvalidhostnames":
				e.tlsOptions = true
				if val != "false" {
					insecure = true
				}
			}
		}
	}
	if tls != nil && ssl != nil && *tls != *ssl {
		return e, errors.New("URI tls and ssl disagree")
	}
	e.TLS = (tls != nil && *tls == "true") || (ssl != nil && *ssl == "true")
	if insecure {
		return e, errors.New("URI disables TLS certificate or hostname checks")
	}
	if rs != nil {
		if *rs == "" || strings.ContainsAny(*rs, "&=?/,") {
			return e, errors.New("URI replicaSet is invalid")
		}
		e.ReplicaSet = *rs
	}
	return e, nil
}

func normalizeHost(raw string) (string, error) {
	h := strings.ToLower(raw)
	if h == "" || strings.Contains(h, "%") {
		return "", errors.New("URI host is invalid (sockets and encoded hosts are not supported)")
	}
	var host, port string
	if strings.HasPrefix(h, "[") {
		end := strings.Index(h, "]")
		if end < 0 {
			return "", errors.New("URI host is invalid")
		}
		ip := net.ParseIP(h[1:end])
		if ip == nil || ip.To4() != nil {
			return "", errors.New("URI host is invalid")
		}
		host = "[" + ip.String() + "]"
		switch tail := h[end+1:]; {
		case tail == "":
		case strings.HasPrefix(tail, ":"):
			port = tail[1:]
		default:
			return "", errors.New("URI host is invalid")
		}
	} else {
		var found bool
		host, port, found = strings.Cut(h, ":")
		if host == "" || (found && port == "") || strings.Contains(port, ":") {
			return "", errors.New("URI host is invalid")
		}
		for _, c := range host {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
				return "", errors.New("URI host is invalid")
			}
		}
	}
	if port == "" {
		port = "27017"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strings.HasPrefix(port, "+") {
		return "", errors.New("URI port is invalid")
	}
	return host + ":" + strconv.Itoa(n), nil
}
