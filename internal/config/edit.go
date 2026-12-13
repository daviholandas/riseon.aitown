package config

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// DomainRE matches a lower-case DNS name with at least two labels (example.com, internal.example.com).
var DomainRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// ApplyDomain sets the base domain and every field that follows from it, so the operator names the domain once:
// internal_domain (internal.<domain>), the Headscale URL and base domain, and the Forgejo URL.
func (c *Config) ApplyDomain(domain string) error {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !DomainRE.MatchString(domain) {
		return fmt.Errorf("invalid domain %q (expected a name such as example.com)", domain)
	}
	c.Domain = domain
	c.InternalDomain = "internal." + domain
	c.Headscale.URL = "https://headscale." + domain
	c.Headscale.BaseDomain = c.InternalDomain
	if strings.EqualFold(c.Forge.Provider, "forgejo") {
		c.Forge.URL = "https://forge." + c.InternalDomain
	}
	return nil
}

// Keys lists every settable key as a dotted YAML path (for example "hub.host"). `version` is not settable.
func Keys() []string {
	var keys []string
	collectKeys(reflect.TypeOf(Config{}), "", &keys)
	sort.Strings(keys)
	return keys
}

func collectKeys(t reflect.Type, prefix string, keys *[]string) {
	for i := 0; i < t.NumField(); i++ {
		name := yamlName(t.Field(i))
		if name == "" {
			continue
		}
		path := prefix + name
		if t.Field(i).Type.Kind() == reflect.Struct {
			collectKeys(t.Field(i).Type, path+".", keys)
			continue
		}
		if path != "version" && isLeaf(t.Field(i).Type.Kind()) {
			*keys = append(*keys, path)
		}
	}
}

func yamlName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	return name
}

func isLeaf(k reflect.Kind) bool {
	return k == reflect.String || k == reflect.Int || k == reflect.Bool
}

// field resolves a dotted YAML path to a settable leaf of root.
func field(root reflect.Value, key string) (reflect.Value, error) {
	cur := root
	for _, part := range strings.Split(strings.TrimSpace(key), ".") {
		if cur.Kind() != reflect.Struct {
			return reflect.Value{}, unknownKey(key)
		}
		next, found := reflect.Value{}, false
		for i := 0; i < cur.NumField(); i++ {
			if yamlName(cur.Type().Field(i)) == part {
				next, found = cur.Field(i), true
				break
			}
		}
		if !found {
			return reflect.Value{}, unknownKey(key)
		}
		cur = next
	}
	if key == "version" || !isLeaf(cur.Kind()) {
		return reflect.Value{}, unknownKey(key)
	}
	return cur, nil
}

func unknownKey(key string) error {
	return fmt.Errorf("unknown or read-only key %q (valid keys: %s)", key, strings.Join(Keys(), ", "))
}

// Get returns the value at a dotted YAML path such as "hub.host".
func (c Config) Get(key string) (string, error) {
	f, err := field(reflect.ValueOf(&c).Elem(), key)
	if err != nil {
		return "", err
	}
	return fmt.Sprint(f.Interface()), nil
}

// Set assigns one value by dotted YAML path. It only edits the named key (set `domain` does not rewrite
// `internal_domain`: use ApplyDomain, which `aitown configure` calls, for that); Save validates the result.
func (c *Config) Set(key, value string) error {
	f, err := field(reflect.ValueOf(c).Elem(), key)
	if err != nil {
		return err
	}
	value = strings.TrimSpace(value)
	switch f.Kind() {
	case reflect.String:
		f.SetString(value)
	case reflect.Int:
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("%s needs a whole number, got %q", key, value)
		}
		f.SetInt(int64(n))
	case reflect.Bool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("%s needs true or false, got %q", key, value)
		}
		f.SetBool(b)
	}
	return nil
}
