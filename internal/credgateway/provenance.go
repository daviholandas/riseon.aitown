package credgateway

import (
	"bytes"
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

// MaxProvenanceURLLength bounds a URL the gateway approves or forwards for reading.
const MaxProvenanceURLLength = 4096

// maxRecordedPerResponse bounds how many result URLs one search response may approve.
const maxRecordedPerResponse = 200

// errProvenance is returned for a fetch whose URL is not approved.
var errProvenance = errors.New("URL not approved")

// normalizedURL is the comparison form of a URL: scheme-insensitive, lowercase host without default port,
// decoded path without a trailing slash, no fragment, canonical (sorted) query.
type normalizedURL struct {
	host  string
	key   string // host + path
	query string // url.Values.Encode() form, "" when there is none
}

func normalizeURL(raw string) (normalizedURL, error) {
	if len(raw) > MaxProvenanceURLLength {
		return normalizedURL{}, errors.New("URL too long")
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return normalizedURL{}, errors.New("invalid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return normalizedURL{}, errors.New("only http(s) URLs can be read")
	}
	if u.User != nil {
		return normalizedURL{}, errors.New("URLs with userinfo cannot be read")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return normalizedURL{}, errors.New("URL has no host")
	}
	hostport := host
	if port := u.Port(); port != "" && !(scheme == "http" && port == "80") && !(scheme == "https" && port == "443") {
		hostport = host + ":" + port
	}
	path := u.Path
	if path == "" {
		path = "/"
	}
	if len(path) > 1 {
		path = strings.TrimSuffix(path, "/")
	}
	return normalizedURL{host: host, key: hostport + path, query: u.Query().Encode()}, nil
}

// urlStore holds the approved URLs: per host+path, the exact canonical queries seen. Bounded (oldest evicted)
// and expiring; safe for concurrent use.
type urlStore struct {
	mu      sync.Mutex
	max     int
	ttl     time.Duration
	now     func() time.Time
	entries map[string]*list.Element
	order   *list.List // front = most recently recorded
	size    int
}

type storeEntry struct {
	key     string
	queries map[string]time.Time
}

func newURLStore(max int, ttl time.Duration) *urlStore {
	return &urlStore{max: max, ttl: ttl, now: time.Now, entries: map[string]*list.Element{}, order: list.New()}
}

func (s *urlStore) record(n normalizedURL) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	el, ok := s.entries[n.key]
	if !ok {
		el = s.order.PushFront(&storeEntry{key: n.key, queries: map[string]time.Time{}})
		s.entries[n.key] = el
	} else {
		s.order.MoveToFront(el)
	}
	e := el.Value.(*storeEntry)
	if _, seen := e.queries[n.query]; !seen {
		s.size++
	}
	e.queries[n.query] = now
	for s.size > s.max {
		oldest := s.order.Back()
		if oldest == nil || oldest == el {
			break
		}
		oe := oldest.Value.(*storeEntry)
		s.size -= len(oe.queries)
		delete(s.entries, oe.key)
		s.order.Remove(oldest)
	}
}

// approved: the exact query was seen for host+path, or the request has no query and host+path was seen.
func (s *urlStore) approved(n normalizedURL) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.entries[n.key]
	if !ok {
		return false
	}
	e := el.Value.(*storeEntry)
	cutoff := s.now().Add(-s.ttl)
	for q, seen := range e.queries {
		if seen.Before(cutoff) {
			delete(e.queries, q)
			s.size--
		}
	}
	if len(e.queries) == 0 {
		delete(s.entries, n.key)
		s.order.Remove(el)
		return false
	}
	if n.query == "" {
		return true
	}
	_, ok = e.queries[n.query]
	return ok
}

// approve checks one requested URL against the trusted hosts and the store.
func (pv *Provenance) approve(raw string) (normalizedURL, error) {
	n, err := normalizeURL(raw)
	if err != nil {
		return n, err
	}
	if n.query == "" && pv.trusted[n.host] {
		return n, nil
	}
	if pv.store.approved(n) {
		return n, nil
	}
	return n, errProvenance
}

// checkRequest validates a JSON request body on a provenance route. For fetch paths it returns the hosts of the
// approved URLs (for the audit log). The body must be one JSON object whose top-level fields are all allowed.
func (pv *Provenance) checkRequest(path string, body []byte) ([]string, error) {
	var obj map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, errors.New("request body must be a JSON object")
	}
	if dec.More() {
		return nil, errors.New("request body must be a single JSON object")
	}
	for field := range obj {
		if !pv.fields[path][field] {
			return nil, fmt.Errorf("request field %q is not allowed", field)
		}
	}
	if !pv.fetch[path] {
		return nil, nil
	}
	var urls []string
	if raw, ok := obj["url"]; ok {
		var u string
		if err := json.Unmarshal(raw, &u); err != nil {
			return nil, errors.New("url must be a string")
		}
		urls = append(urls, u)
	}
	if raw, ok := obj["urls"]; ok {
		var us []string
		if err := json.Unmarshal(raw, &us); err != nil {
			return nil, errors.New("urls must be an array of strings")
		}
		urls = append(urls, us...)
	}
	if len(urls) == 0 {
		return nil, errors.New("request has no url")
	}
	hosts := make([]string, 0, len(urls))
	for _, u := range urls {
		n, err := pv.approve(u)
		if err != nil {
			if n.host != "" {
				return nil, fmt.Errorf("%w: %s", err, n.host)
			}
			return nil, err
		}
		hosts = append(hosts, n.host)
	}
	return hosts, nil
}

// recordResults approves the items of the ResultArrays arrays (Firecrawl `data.web[]`, `data.news[]`,
// `data.images[]`) in a search response: the `url` of an object item, or a string item itself. Nothing else is
// read: free text (titles, descriptions) and any other array (such as the `links` of a scraped page) never
// approve anything. It returns how many URLs were recorded.
func (pv *Provenance) recordResults(body []byte) int {
	var doc any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return 0
	}
	count := 0
	add := func(item any) {
		s, ok := item.(string)
		if obj, isObj := item.(map[string]any); isObj {
			s, ok = obj["url"].(string)
		}
		if !ok {
			return
		}
		if n, err := normalizeURL(s); err == nil {
			pv.store.record(n)
			count++
		}
	}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			for k, child := range t {
				if arr, ok := child.([]any); ok && pv.results[k] {
					for _, item := range arr {
						if count >= maxRecordedPerResponse {
							return
						}
						add(item)
					}
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range t {
				walk(child)
			}
		}
	}
	walk(doc)
	return count
}
