package projects

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf16"
)

// BundleID reads CFBundleIdentifier from an app's Info.plist (XML or binary: Xcode writes binary).
func BundleID(app string) (string, error) {
	b, err := os.ReadFile(filepath.Join(app, "Info.plist"))
	if err != nil {
		return "", errors.New("no Info.plist: not an app bundle")
	}
	var id string
	if bytes.HasPrefix(b, []byte("bplist00")) {
		id, err = binaryPlistString(b, "CFBundleIdentifier")
	} else {
		id, err = xmlPlistString(b, "CFBundleIdentifier")
	}
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New("Info.plist has no CFBundleIdentifier")
	}
	return id, nil
}

// xmlPlistString finds <key>k</key><string>v</string> in the top dictionary.
func xmlPlistString(b []byte, key string) (string, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	depth, wantValue := 0, false
	for {
		tok, err := d.Token()
		if err != nil {
			return "", fmt.Errorf("Info.plist: %s not found", key)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth != 3 { // plist > dict > key|string
				wantValue = false
				continue
			}
			var s string
			if t.Name.Local == "key" || t.Name.Local == "string" {
				if err := d.DecodeElement(&s, &t); err != nil {
					return "", err
				}
				depth--
				if t.Name.Local == "key" {
					wantValue = s == key
				} else if wantValue {
					return s, nil
				}
				continue
			}
			wantValue = false
		case xml.EndElement:
			depth--
		}
	}
}

// binaryPlistString reads a string value of the top dictionary of a "bplist00" file.
func binaryPlistString(b []byte, key string) (string, error) {
	if len(b) < 40 {
		return "", errors.New("Info.plist: truncated")
	}
	tr := b[len(b)-32:]
	offSize, refSize := int(tr[6]), int(tr[7])
	numObjs := binary.BigEndian.Uint64(tr[8:16])
	top := binary.BigEndian.Uint64(tr[16:24])
	tableOff := binary.BigEndian.Uint64(tr[24:32])
	if offSize < 1 || offSize > 8 || refSize < 1 || refSize > 8 || numObjs > 1<<20 || tableOff >= uint64(len(b)) {
		return "", errors.New("Info.plist: bad binary plist trailer")
	}
	readN := func(p []byte) uint64 {
		var v uint64
		for _, x := range p {
			v = v<<8 | uint64(x)
		}
		return v
	}
	objOff := func(i uint64) (int, error) {
		if i >= numObjs {
			return 0, errors.New("Info.plist: bad object reference")
		}
		p := int(tableOff) + int(i)*offSize
		if p+offSize > len(b) {
			return 0, errors.New("Info.plist: bad offset table")
		}
		o := readN(b[p : p+offSize])
		if o >= uint64(len(b)) {
			return 0, errors.New("Info.plist: bad object offset")
		}
		return int(o), nil
	}
	// length of an object whose low nibble is 0xF: an int object follows
	length := func(o int) (int, int, error) {
		n := int(b[o] & 0x0f)
		if n != 0x0f {
			return n, o + 1, nil
		}
		if o+1 >= len(b) || b[o+1]>>4 != 0x1 {
			return 0, 0, errors.New("Info.plist: bad length")
		}
		sz := 1 << (b[o+1] & 0x0f)
		if o+2+sz > len(b) || sz > 8 {
			return 0, 0, errors.New("Info.plist: bad length")
		}
		return int(readN(b[o+2 : o+2+sz])), o + 2 + sz, nil
	}
	str := func(i uint64) (string, bool, error) {
		o, err := objOff(i)
		if err != nil {
			return "", false, err
		}
		kind := b[o] >> 4
		if kind != 0x5 && kind != 0x6 {
			return "", false, nil
		}
		n, start, err := length(o)
		if err != nil {
			return "", false, err
		}
		if kind == 0x5 {
			if start+n > len(b) {
				return "", false, errors.New("Info.plist: bad string")
			}
			return string(b[start : start+n]), true, nil
		}
		if start+2*n > len(b) {
			return "", false, errors.New("Info.plist: bad string")
		}
		u := make([]uint16, n)
		for k := range u {
			u[k] = binary.BigEndian.Uint16(b[start+2*k:])
		}
		return string(utf16.Decode(u)), true, nil
	}
	o, err := objOff(top)
	if err != nil {
		return "", err
	}
	if b[o]>>4 != 0xd {
		return "", errors.New("Info.plist: the top object is not a dictionary")
	}
	n, start, err := length(o)
	if err != nil {
		return "", err
	}
	if start+2*n*refSize > len(b) {
		return "", errors.New("Info.plist: bad dictionary")
	}
	for k := 0; k < n; k++ {
		kr := readN(b[start+k*refSize : start+(k+1)*refSize])
		ks, ok, err := str(kr)
		if err != nil {
			return "", err
		}
		if ok && ks == key {
			vr := readN(b[start+(n+k)*refSize : start+(n+k+1)*refSize])
			v, ok, err := str(vr)
			if err != nil || !ok {
				return "", fmt.Errorf("Info.plist: %s is not a string", key)
			}
			return v, nil
		}
	}
	return "", fmt.Errorf("Info.plist: %s not found", key)
}
