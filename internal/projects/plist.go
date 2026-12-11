package projects

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// BundleID reads CFBundleIdentifier from an app's Info.plist (XML or binary: Xcode writes binary).
func BundleID(app string) (string, error) {
	i, err := ReadAppInfo(app)
	return i.BundleID, err
}

// AppInfo is what a built app's Info.plist says about it.
type AppInfo struct {
	BundleID string
	Title    string // the name under its icon: CFBundleDisplayName, else CFBundleName, else the .app's name
	Platform string // "simulator" or "device" (a build for a real iPhone), "" when the plist does not say
}

// ReadAppInfo reads an app bundle's Info.plist.
func ReadAppInfo(app string) (AppInfo, error) {
	b, err := os.ReadFile(filepath.Join(app, "Info.plist"))
	if err != nil {
		return AppInfo{}, errors.New("no Info.plist: not an app bundle")
	}
	get := xmlPlistString
	if bytes.HasPrefix(b, []byte("bplist00")) {
		get = binaryPlistString
	}
	id, err := get(b, "CFBundleIdentifier")
	if err != nil {
		return AppInfo{}, err
	}
	if id == "" {
		return AppInfo{}, errors.New("Info.plist has no CFBundleIdentifier")
	}
	i := AppInfo{BundleID: id}
	for _, k := range []string{"CFBundleDisplayName", "CFBundleName"} {
		if v, err := get(b, k); err == nil && strings.TrimSpace(v) != "" {
			i.Title = strings.TrimSpace(v)
			break
		}
	}
	if i.Title == "" {
		i.Title = strings.TrimSuffix(filepath.Base(app), ".app")
	}
	// Xcode writes DTPlatformName (iphoneos | iphonesimulator, also appletv…, watch…, xr…) and
	// CFBundleSupportedPlatforms ([iPhoneOS] | [iPhoneSimulator]); either tells a device build from a simulator build.
	for _, k := range []string{"DTPlatformName", "CFBundleSupportedPlatforms", "DTSDKName"} {
		v, err := get(b, k)
		if err != nil || v == "" {
			continue
		}
		if strings.Contains(strings.ToLower(v), "simulator") {
			i.Platform = "simulator"
		} else {
			i.Platform = "device"
		}
		break
	}
	return i, nil
}

// xmlPlistString finds <key>k</key><string>v</string> in the top dictionary (a list's first string for a list).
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
			if wantValue && t.Name.Local == "array" { // a list (CFBundleSupportedPlatforms): its first string
				var l struct {
					S []string `xml:"string"`
				}
				if err := d.DecodeElement(&l, &t); err != nil || len(l.S) == 0 {
					return "", fmt.Errorf("Info.plist: %s is not a string", key)
				}
				return l.S[0], nil
			}
			wantValue = false
		case xml.EndElement:
			depth--
		}
	}
}

// binaryPlistString reads a string value of the top dictionary of a "bplist00" file (a list's first string for a list).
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
			if err == nil && !ok { // a list (CFBundleSupportedPlatforms): its first string
				if o, oerr := objOff(vr); oerr == nil && b[o]>>4 == 0xa {
					if cnt, at, lerr := length(o); lerr == nil && cnt > 0 && at+refSize <= len(b) {
						v, ok, err = str(readN(b[at : at+refSize]))
					}
				}
			}
			if err != nil || !ok {
				return "", fmt.Errorf("Info.plist: %s is not a string", key)
			}
			return v, nil
		}
	}
	return "", fmt.Errorf("Info.plist: %s not found", key)
}
