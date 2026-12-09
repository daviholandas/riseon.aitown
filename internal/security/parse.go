package security

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// m is a generic decoded YAML/JSON mapping.
type m = map[string]any

func asMap(v any) m {
	x, _ := v.(map[string]any)
	return x
}

func asList(v any) []any {
	x, _ := v.([]any)
	return x
}

// str returns the scalar as a string ("" for maps, lists and nil).
func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool, int, int64, uint64, float64:
		return fmt.Sprint(t)
	}
	return ""
}

// get walks nested maps by key and returns nil when any hop is missing.
func get(v any, keys ...string) any {
	cur := v
	for _, k := range keys {
		mm := asMap(cur)
		if mm == nil {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

// walk visits every map entry (key, value) and every list element (key "") depth-first.
func walk(v any, fn func(key string, val any)) {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			fn(k, c)
			walk(c, fn)
		}
	case []any:
		for _, c := range t {
			fn("", c)
			walk(c, fn)
		}
	}
}

func decodeYAMLDocs(raw []byte) ([]m, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var docs []m
	for {
		var doc any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}
		if mm := asMap(doc); mm != nil {
			docs = append(docs, mm)
		}
	}
}

func (r repo) read(rel string) (string, error) {
	b, err := os.ReadFile(filepath.Join(r.dir, rel))
	return string(b), err
}

func (r repo) yamlDocs(rel string) ([]m, error) {
	raw, err := os.ReadFile(filepath.Join(r.dir, rel))
	if err != nil {
		return nil, err
	}
	docs, err := decodeYAMLDocs(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	return docs, nil
}

// yamlDoc returns the first YAML document of rel.
func (r repo) yamlDoc(rel string) (m, error) {
	docs, err := r.yamlDocs(rel)
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return nil, fmt.Errorf("%s: empty document", rel)
	}
	return docs[0], nil
}

type repo struct{ dir string }

type srcDoc struct {
	File string
	Doc  m
}

// yamlTree decodes every *.yaml/*.yml file under rel (multi-document aware) and
// returns the decoded documents plus any parse errors.
func (r repo) yamlTree(rel string) (docs []srcDoc, errs []string) {
	root := filepath.Join(r.dir, rel)
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".yaml" && ext != ".yml" {
			return nil
		}
		rp, _ := filepath.Rel(r.dir, path)
		rp = filepath.ToSlash(rp)
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			errs = append(errs, rp+": "+rerr.Error())
			return nil
		}
		ds, derr := decodeYAMLDocs(raw)
		if derr != nil {
			errs = append(errs, rp+": "+derr.Error())
			return nil
		}
		for _, d := range ds {
			docs = append(docs, srcDoc{File: rp, Doc: d})
		}
		return nil
	})
	sort.Slice(docs, func(i, j int) bool { return docs[i].File < docs[j].File })
	return docs, errs
}

func docKind(d m) string { return str(d["kind"]) }
func docName(d m) string { return str(get(d, "metadata", "name")) }
func docNS(d m) string   { return str(get(d, "metadata", "namespace")) }

// stripHuJSON removes // and /* */ comments (outside strings) and trailing commas so the
// result is strict JSON.
func stripHuJSON(src string) string {
	var out bytes.Buffer
	inStr, esc := false, false
	for i := 0; i < len(src); i++ {
		c := src[i]
		if inStr {
			out.WriteByte(c)
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch {
		case c == '"':
			inStr = true
			out.WriteByte(c)
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			out.WriteByte('\n')
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
		case c == '}' || c == ']':
			b := bytes.TrimRight(out.Bytes(), " \t\r\n")
			if len(b) > 0 && b[len(b)-1] == ',' {
				b = b[:len(b)-1]
			}
			out.Truncate(len(b))
			out.WriteByte(c)
		default:
			out.WriteByte(c)
		}
	}
	return out.String()
}

func parseHuJSON(src string) (m, error) {
	var doc any
	if err := json.Unmarshal([]byte(stripHuJSON(src)), &doc); err != nil {
		return nil, err
	}
	mm := asMap(doc)
	if mm == nil {
		return nil, errors.New("top-level value is not an object")
	}
	return mm, nil
}

var composeVarRE = regexp.MustCompile(`\$\{[^}]*\}`)

// envMap normalizes a Compose `environment` (map or KEY=VALUE list).
func envMap(v any) map[string]string {
	out := map[string]string{}
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			out[k] = str(val)
		}
	case []any:
		for _, it := range t {
			k, val, _ := strings.Cut(str(it), "=")
			out[k] = val
		}
	}
	return out
}

// volumeStrings normalizes Compose short and long volume syntax to "source:target" strings.
func volumeStrings(v any) []string {
	var out []string
	for _, it := range asList(v) {
		if s, ok := it.(string); ok {
			out = append(out, s)
			continue
		}
		if mm := asMap(it); mm != nil {
			out = append(out, str(mm["source"])+":"+str(mm["target"]))
		}
	}
	return out
}

func stringList(v any) []string {
	var out []string
	for _, it := range asList(v) {
		out = append(out, str(it))
	}
	return out
}
