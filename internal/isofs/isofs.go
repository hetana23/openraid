// Package isofs reads files out of an ISO 9660 image and writes small ones,
// without mounting anything: openraidd takes the disk and network drivers
// out of a virtio-win CD and hands them to Windows Setup on a CD of their
// own (internal/vms/inject.go).
package isofs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf16"
)

const (
	sector  = 2048
	maxDir  = 4 << 20 // a directory bigger than this is not a driver CD
	flagDir = 2
)

// Entry is a file or folder in an image.
type Entry struct {
	Name string
	Dir  bool
	Size int64
	lba  int64
}

// Image is an ISO 9660 image to read. Names come from Rock Ridge when the
// image has it, else the plain ones; lookups ignore case.
type Image struct {
	r    io.ReaderAt
	root Entry
}

// Open reads the volume descriptor.
func Open(r io.ReaderAt) (*Image, error) {
	b := make([]byte, sector)
	for s := int64(16); s < 64; s++ {
		if _, err := r.ReadAt(b, s*sector); err != nil {
			return nil, fmt.Errorf("not an ISO 9660 image: %w", err)
		}
		if string(b[1:6]) != "CD001" || b[0] == 255 {
			break
		}
		if b[0] == 1 {
			return &Image{r: r, root: Entry{Dir: true, lba: int64(binary.LittleEndian.Uint32(b[158:])), Size: int64(binary.LittleEndian.Uint32(b[166:]))}}, nil
		}
	}
	return nil, errors.New("not an ISO 9660 image")
}

func (im *Image) list(d Entry) ([]Entry, error) {
	if !d.Dir || d.Size > maxDir {
		return nil, errors.New("not a folder")
	}
	b := make([]byte, d.Size)
	if _, err := im.r.ReadAt(b, d.lba*sector); err != nil {
		return nil, err
	}
	var out []Entry
	for i := 0; i < len(b); {
		n := int(b[i])
		if n == 0 { // records do not cross a sector
			i = (i/sector + 1) * sector
			continue
		}
		if n < 34 || i+n > len(b) || 33+int(b[i+32]) > n {
			return nil, errors.New("damaged folder in the ISO image")
		}
		rec := b[i : i+n]
		i += n
		id := rec[33 : 33+int(rec[32])]
		if len(id) == 1 && id[0] < 2 {
			continue // . and ..
		}
		name, _, _ := strings.Cut(string(id), ";")
		name = strings.TrimSuffix(name, ".")
		su := 33 + len(id)
		if len(id)%2 == 0 {
			su++
		}
		if rr := rockRidgeName(rec[min(su, n):]); rr != "" {
			name = rr
		}
		out = append(out, Entry{Name: name, Dir: rec[25]&flagDir != 0, lba: int64(binary.LittleEndian.Uint32(rec[2:])), Size: int64(binary.LittleEndian.Uint32(rec[10:]))})
	}
	return out, nil
}

// rockRidgeName joins the NM fields of a record's system use area.
func rockRidgeName(su []byte) string {
	var name strings.Builder
	for len(su) >= 4 {
		n := int(su[2])
		if n < 4 || n > len(su) {
			break
		}
		if string(su[:2]) == "NM" && n > 5 {
			name.Write(su[5:n])
		}
		su = su[n:]
	}
	return name.String()
}

func (im *Image) find(p string) (Entry, error) {
	e := im.root
	for part := range strings.SplitSeq(strings.Trim(path.Clean("/"+p), "/"), "/") {
		if part == "" {
			continue
		}
		es, err := im.list(e)
		if err != nil {
			return Entry{}, err
		}
		i := slices.IndexFunc(es, func(x Entry) bool { return strings.EqualFold(x.Name, part) })
		if i < 0 {
			return Entry{}, fmt.Errorf("%s is not in the ISO image", p)
		}
		e = es[i]
	}
	return e, nil
}

// ReadDir lists a folder.
func (im *Image) ReadDir(p string) ([]Entry, error) {
	e, err := im.find(p)
	if err != nil {
		return nil, err
	}
	return im.list(e)
}

// ReadFile reads a file of at most limit bytes.
func (im *Image) ReadFile(p string, limit int64) ([]byte, error) {
	e, err := im.find(p)
	if err != nil {
		return nil, err
	}
	if e.Dir || e.Size > limit {
		return nil, fmt.Errorf("%s: a folder, or too big", p)
	}
	b := make([]byte, e.Size)
	if _, err := im.r.ReadAt(b, e.lba*sector); err != nil && !(err == io.EOF && e.Size == 0) {
		return nil, err
	}
	return b, nil
}

// node is a folder or file to write.
type node struct {
	name   string // as Windows shows it (Joliet)
	plain  string // ISO 9660 name
	dir    bool
	data   []byte
	kids   []*node
	parent *node
	num    int    // folder number in the path table
	lba    [2]int // plain tree, Joliet tree (files: the same)
	size   [2]int
}

// Build makes an image with the given files (slash-separated paths), for a
// few small files: everything stays in memory. It has the plain ISO 9660
// names and Joliet ones, which Windows uses.
func Build(label string, files map[string][]byte) ([]byte, error) {
	root := &node{dir: true}
	root.parent = root
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		at := root
		parts := strings.Split(p, "/")
		for i, part := range parts {
			if part == "" || part == "." || part == ".." || len(part) > 60 {
				return nil, fmt.Errorf("bad name in the image: %q", p)
			}
			last := i == len(parts)-1
			j := slices.IndexFunc(at.kids, func(n *node) bool { return n.name == part })
			if j < 0 {
				n := &node{name: part, plain: plainName(part, !last), dir: !last, parent: at}
				if slices.ContainsFunc(at.kids, func(k *node) bool { return k.plain == n.plain }) {
					return nil, fmt.Errorf("two names too much alike in the image: %q", p)
				}
				if last {
					n.data = files[p]
				}
				at.kids = append(at.kids, n)
				j = len(at.kids) - 1
			} else if last || !at.kids[j].dir {
				return nil, fmt.Errorf("file and folder of one name: %q", p)
			}
			at = at.kids[j]
		}
	}

	// Sectors: 16 descriptors (3), path tables (4), folders, files.
	next := 16 + 3
	var tables [2][2][]byte // tree, little/big endian
	var tableLBA [2][2]int
	var dirs [2][]*node
	for t := range 2 {
		dirs[t] = folders(root, t)
		for i, d := range dirs[t] {
			d.num = i + 1
			d.size[t] = len(records(d, t))
		}
		n := len(pathTable(dirs[t], t, binary.LittleEndian))
		for e := range 2 {
			tableLBA[t][e] = next
			next += sectors(n)
		}
	}
	for t := range 2 {
		for _, d := range dirs[t] {
			d.lba[t] = next
			next += sectors(d.size[t])
		}
	}
	var all []*node
	for _, d := range dirs[0] {
		for _, k := range d.kids {
			if !k.dir {
				k.lba = [2]int{next, next}
				k.size = [2]int{len(k.data), len(k.data)}
				next += sectors(len(k.data))
				all = append(all, k)
			}
		}
	}
	out := make([]byte, next*sector)
	put := func(lba int, b []byte) { copy(out[lba*sector:], b) }
	for t := range 2 {
		for i, d := range dirs[t] {
			d.num = i + 1
		}
		tables[t][0] = pathTable(dirs[t], t, binary.LittleEndian)
		tables[t][1] = pathTable(dirs[t], t, binary.BigEndian)
		for e := range 2 {
			put(tableLBA[t][e], tables[t][e])
		}
		for _, d := range dirs[t] {
			put(d.lba[t], records(d, t))
		}
		put(16+t, descriptor(label, root, t, next, len(tables[t][0]), tableLBA[t]))
	}
	put(18, append([]byte{255}, "CD001\x01"...))
	for _, f := range all {
		put(f.lba[0], f.data)
	}
	return out, nil
}

func sectors(n int) int { return (n + sector - 1) / sector }

// plainName is a name ISO 9660 allows: A-Z 0-9 _ and one dot.
func plainName(s string, dir bool) string {
	up := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
				return r
			}
			return '_'
		}, strings.ToUpper(s))
	}
	if dir {
		return up(s)[:min(len(up(s)), 31)]
	}
	ext := path.Ext(s)
	base := up(strings.TrimSuffix(s, ext))
	e := up(strings.TrimPrefix(ext, "."))
	return base[:min(len(base), 20)] + "." + e[:min(len(e), 8)] + ";1"
}

func (n *node) id(t int) []byte {
	if t == 0 {
		return []byte(n.plain)
	}
	name := n.name
	if !n.dir {
		name += ";1"
	}
	return ucs2(name)
}

func ucs2(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.BigEndian.AppendUint16(b, u)
	}
	return b
}

// folders lists the folders level by level, in name order: the order the
// path table needs.
func folders(root *node, t int) []*node {
	out := []*node{root}
	for i := 0; i < len(out); i++ {
		slices.SortFunc(out[i].kids, func(a, b *node) int { return bytes.Compare(a.id(t), b.id(t)) })
		for _, k := range out[i].kids {
			if k.dir {
				out = append(out, k)
			}
		}
	}
	return out
}

func pathTable(dirs []*node, t int, o binary.AppendByteOrder) []byte {
	var b []byte
	for i, d := range dirs {
		id := d.id(t)
		if i == 0 {
			id = []byte{0}
		}
		b = append(b, byte(len(id)), 0)
		b = o.AppendUint32(b, uint32(d.lba[t]))
		b = o.AppendUint16(b, uint16(d.parent.num))
		b = append(b, id...)
		if len(id)%2 == 1 {
			b = append(b, 0)
		}
	}
	return b
}

func both32(b []byte, v int) []byte {
	return binary.BigEndian.AppendUint32(binary.LittleEndian.AppendUint32(b, uint32(v)), uint32(v))
}

func both16(b []byte, v int) []byte {
	return binary.BigEndian.AppendUint16(binary.LittleEndian.AppendUint16(b, uint16(v)), uint16(v))
}

func record(n *node, id []byte, t int) []byte {
	size, flags := n.size[t], byte(0)
	if n.dir {
		size, flags = sectors(size)*sector, flagDir
	}
	b := []byte{0, 0}
	b = both32(b, n.lba[t])
	b = both32(b, size)
	b = append(b, 125, 1, 1, 0, 0, 0, 0, flags, 0, 0) // 2025-01-01: the same drivers give the same image
	b = both16(b, 1)
	b = append(append(b, byte(len(id))), id...)
	if len(b)%2 == 1 {
		b = append(b, 0)
	}
	b[0] = byte(len(b))
	return b
}

// records is a folder's content. Files must be in the order of tree t
// (folders sorts them), so t is done as a whole before the other.
func records(d *node, t int) []byte {
	kids := slices.Clone(d.kids)
	slices.SortFunc(kids, func(a, b *node) int { return bytes.Compare(a.id(t), b.id(t)) })
	b := append(record(d, []byte{0}, t), record(d.parent, []byte{1}, t)...)
	for _, k := range kids {
		r := record(k, k.id(t), t)
		if len(b)/sector != (len(b)+len(r)-1)/sector {
			b = append(b, make([]byte, sectors(len(b))*sector-len(b))...)
		}
		b = append(b, r...)
	}
	return append(b, make([]byte, sectors(len(b))*sector-len(b))...)
}

func descriptor(label string, root *node, t, total, table int, lba [2]int) []byte {
	text := func(s string, n int) []byte {
		if t == 0 {
			return []byte(fmt.Sprintf("%-*s", n, s)[:n])
		}
		b := ucs2(fmt.Sprintf("%-*s", n/2, s)[:n/2])
		return append(b, make([]byte, n-len(b))...)
	}
	b := append([]byte{1}, "CD001\x01\x00"...)
	if t == 1 {
		b[0] = 2
	}
	b = append(b, text("", 32)...)
	b = append(b, text(label, 32)...)
	b = append(b, make([]byte, 8)...)
	b = both32(b, total)
	esc := make([]byte, 32)
	if t == 1 {
		copy(esc, "%/E") // Joliet level 3
	}
	b = append(b, esc...)
	b = both16(b, 1)
	b = both16(b, 1)
	b = both16(b, sector)
	b = both32(b, table)
	b = binary.LittleEndian.AppendUint32(b, uint32(lba[0]))
	b = append(b, 0, 0, 0, 0)
	b = binary.BigEndian.AppendUint32(b, uint32(lba[1]))
	b = append(b, 0, 0, 0, 0)
	b = append(b, record(root, []byte{0}, t)...)
	for _, n := range []int{128, 128, 128, 128, 37, 37, 37} {
		b = append(b, text("", n)...)
	}
	for range 4 { // no dates
		b = append(append(b, "0000000000000000"...), 0)
	}
	return append(b, 1)
}
