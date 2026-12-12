package projects

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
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
	Version  string // optional version name
	Title    string // the name under its icon: CFBundleDisplayName, else CFBundleName, else the .app's name
	Platform string // "simulator" or "device" (a build for a real iPhone), "" when the plist does not say
}

// ReadAppInfo reads an app bundle's Info.plist.
func ReadAppInfo(app string) (AppInfo, error) {
	return ProjectAppInfo(app, ".", DefaultLimits.InspectBytes)
}

func ProjectAppInfo(dir, app string, limit int64) (AppInfo, error) {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return AppInfo{}, err
	}
	defer tree.Close()
	if strings.EqualFold(filepath.Ext(app), ".apk") {
		f, err := tree.Open(app)
		if err != nil {
			return AppInfo{}, err
		}
		defer f.Close()
		return readAPK(f, limit)
	}
	return readAppInfo(tree, app, limit)
}

func readRegular(tree *os.Root, name string, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = DefaultLimits.InspectBytes
	}
	fi, err := tree.Stat(name)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil, fmt.Errorf("invalid project file %s", name)
	}
	f, err := tree.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("project file %s too large", name)
	}
	return b, err
}

func readAppInfo(tree *os.Root, app string, limit int64) (AppInfo, error) {
	b, err := readRegular(tree, filepath.Join(app, "Info.plist"), limit)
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
		i.Title = strings.TrimSuffix(filepath.Base(filepath.Join(tree.Name(), app)), ".app")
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
	if offSize < 1 || offSize > 8 || refSize < 1 || refSize > 8 || numObjs > 1<<20 || tableOff >= uint64(len(b)-32) || numObjs > (uint64(len(b)-32)-tableOff)/uint64(offSize) {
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
		if o >= tableOff {
			return 0, errors.New("Info.plist: bad object offset")
		}
		return int(o), nil
	}
	// length of an object whose low nibble is 0xF: an int object follows
	length := func(o, width int) (int, int, error) {
		n, start := uint64(b[o]&15), o+1
		end := int(tableOff)
		if n == 15 {
			if start >= end || b[start]>>4 != 1 {
				return 0, 0, errors.New("Info.plist: bad length")
			}
			sz := 1 << (b[start] & 15)
			start++
			if sz > 8 || sz > end-start {
				return 0, 0, errors.New("Info.plist: bad length")
			}
			n = readN(b[start : start+sz])
			start += sz
		}
		if n > uint64((end-start)/width) {
			return 0, 0, errors.New("Info.plist: bad length")
		}
		return int(n), start, nil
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
		n, start, err := length(o, int(kind)-4)
		if err != nil {
			return "", false, err
		}
		if kind == 0x5 {
			return string(b[start : start+n]), true, nil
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
	n, start, err := length(o, 2*refSize)
	if err != nil {
		return "", err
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
					if cnt, at, lerr := length(o, refSize); lerr == nil && cnt > 0 {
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
