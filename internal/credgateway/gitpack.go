package credgateway

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// Git object types as encoded in a packfile entry header.
const (
	gitTypeCommit byte = 1
	gitTypeTree   byte = 2
	gitTypeBlob   byte = 3
)

// gitObject is one loose Git object (already hashed) ready to be written into a packfile.
type gitObject struct {
	typ  byte
	data []byte
	sha  [20]byte
}

func gitTypeName(typ byte) string {
	switch typ {
	case gitTypeCommit:
		return "commit"
	case gitTypeTree:
		return "tree"
	default:
		return "blob"
	}
}

// newGitObject hashes `type <len>\0<data>` exactly as Git does, so the sha is the real object id.
func newGitObject(typ byte, data []byte) gitObject {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d\x00", gitTypeName(typ), len(data))
	h.Write(data)
	var sum [20]byte
	copy(sum[:], h.Sum(nil))
	return gitObject{typ: typ, data: data, sha: sum}
}

func hexObject(sha [20]byte) string { return hex.EncodeToString(sha[:]) }

// pathNode is one directory of the snapshot tree being built.
type pathNode struct {
	files map[string]snapshotFile
	dirs  map[string]*pathNode
}

func newPathNode() *pathNode {
	return &pathNode{files: map[string]snapshotFile{}, dirs: map[string]*pathNode{}}
}

// insert places one file at its slash-separated path. It reports false when the path collides with an existing
// entry (a file used as a directory, a directory used as a file, or a duplicate).
func (n *pathNode) insert(path string, f snapshotFile) bool {
	parts := strings.Split(path, "/")
	node := n
	for i, part := range parts[:len(parts)-1] {
		if _, clash := node.files[part]; clash {
			return false
		}
		if node.dirs[part] == nil {
			node.dirs[part] = newPathNode()
		}
		node = node.dirs[part]
		_ = i
	}
	name := parts[len(parts)-1]
	if _, clash := node.files[name]; clash {
		return false
	}
	if _, clash := node.dirs[name]; clash {
		return false
	}
	node.files[name] = f
	return true
}

// build writes the tree objects of this directory (children first) and returns the sha of its own tree.
// Entries are sorted exactly as Git sorts them: by name bytes, directories compared with a trailing slash.
func (n *pathNode) build(objects *[]gitObject) [20]byte {
	type entry struct {
		name string
		mode string
		sha  [20]byte
		dir  bool
	}
	entries := make([]entry, 0, len(n.files)+len(n.dirs))
	for name, f := range n.files {
		entries = append(entries, entry{name: name, mode: f.mode, sha: f.sha})
	}
	for name, d := range n.dirs {
		entries = append(entries, entry{name: name, mode: "40000", sha: d.build(objects), dir: true})
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i].name, entries[j].name
		if entries[i].dir {
			a += "/"
		}
		if entries[j].dir {
			b += "/"
		}
		return a < b
	})
	var buf bytes.Buffer
	for _, e := range entries {
		buf.WriteString(e.mode)
		buf.WriteByte(' ')
		buf.WriteString(e.name)
		buf.WriteByte(0)
		buf.Write(e.sha[:])
	}
	obj := newGitObject(gitTypeTree, buf.Bytes())
	*objects = append(*objects, obj)
	return obj.sha
}

// commitObject builds a parentless commit. An empty parent list is what makes the import history-free.
func commitObject(tree [20]byte, name, email string, when int64, message string) gitObject {
	var b strings.Builder
	fmt.Fprintf(&b, "tree %s\n", hexObject(tree))
	fmt.Fprintf(&b, "author %s <%s> %d +0000\n", name, email, when)
	fmt.Fprintf(&b, "committer %s <%s> %d +0000\n", name, email, when)
	b.WriteString("\n")
	b.WriteString(message)
	if !strings.HasSuffix(message, "\n") {
		b.WriteString("\n")
	}
	return newGitObject(gitTypeCommit, []byte(b.String()))
}

// packEntryHeader encodes the type/size header of one packfile entry (pack version 2).
func packEntryHeader(typ byte, size uint64) []byte {
	var out []byte
	c := typ<<4 | byte(size&0x0f)
	size >>= 4
	for size > 0 {
		out = append(out, c|0x80)
		c = byte(size & 0x7f)
		size >>= 7
	}
	return append(out, c)
}

// buildPack writes a self-contained packfile (no deltas) holding every object of the new repository.
func buildPack(objects []gitObject) ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteString("PACK")
	var head [8]byte
	binary.BigEndian.PutUint32(head[0:4], 2)
	binary.BigEndian.PutUint32(head[4:8], uint32(len(objects)))
	buf.Write(head[:])
	for _, o := range objects {
		buf.Write(packEntryHeader(o.typ, uint64(len(o.data))))
		zw := zlib.NewWriter(&buf)
		if _, err := zw.Write(o.data); err != nil {
			return nil, fmt.Errorf("compress object: %w", err)
		}
		if err := zw.Close(); err != nil {
			return nil, fmt.Errorf("compress object: %w", err)
		}
	}
	sum := sha1.Sum(buf.Bytes())
	buf.Write(sum[:])
	return buf.Bytes(), nil
}

// pktLine frames one payload of the Git wire protocol.
func pktLine(payload string) string { return fmt.Sprintf("%04x%s", len(payload)+4, payload) }

const pktFlush = "0000"

// receivePackBody is the `git-receive-pack` request creating one ref from one packfile: the command line is
// `<old-id> <new-id> <ref>` with an all-zero old id, followed by the capability list after a NUL.
func receivePackBody(ref string, commit [20]byte, pack []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString(pktLine(strings.Repeat("0", 40) + " " + hexObject(commit) + " " + ref + "\x00report-status\n"))
	buf.WriteString(pktFlush)
	buf.Write(pack)
	return buf.Bytes()
}

// receiveStatus is the outcome reported by `git-receive-pack` with the report-status capability.
type receiveStatus struct {
	unpackOK bool
	refOK    bool
	refError string
}

// parseReceiveStatus reads the pkt-lines of a report-status response.
func parseReceiveStatus(body []byte) receiveStatus {
	var st receiveStatus
	for len(body) >= 4 {
		var n int
		if _, err := fmt.Sscanf(string(body[:4]), "%04x", &n); err != nil || n < 4 || n > len(body) {
			return st
		}
		if n == 4 { // flush packet
			body = body[4:]
			continue
		}
		line := string(body[4:n])
		body = body[n:]
		switch {
		case strings.HasPrefix(line, "unpack ok"):
			st.unpackOK = true
		case strings.HasPrefix(line, "ok "):
			st.refOK = true
		case strings.HasPrefix(line, "ng "):
			st.refError = strings.TrimSpace(strings.TrimPrefix(line, "ng "))
		}
	}
	return st
}
