package projects

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const androidManifest = "AndroidManifest.xml"

type apkReadBudget struct {
	io.ReaderAt
	left int64
}

func (r *apkReadBudget) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) > r.left {
		return 0, errors.New("APK ZIP inspection exceeds its read limit")
	}
	n, err := r.ReaderAt.ReadAt(p, off)
	r.left -= int64(n)
	return n, err
}

func readAPK(f *os.File, limit int64) (AppInfo, error) {
	if limit <= 0 {
		limit = DefaultLimits.InspectBytes
	}
	info, err := f.Stat()
	if err != nil {
		return AppInfo{}, err
	}
	if !info.Mode().IsRegular() {
		return AppInfo{}, errors.New("APK must be a regular file")
	}
	z, err := zip.NewReader(&apkReadBudget{ReaderAt: f, left: 32<<20 + limit}, info.Size())
	if err != nil {
		return AppInfo{}, fmt.Errorf("invalid APK ZIP: %w", err)
	}
	var manifest *zip.File
	for _, entry := range z.File {
		if entry.Name == androidManifest {
			if manifest != nil {
				return AppInfo{}, errors.New("APK contains multiple AndroidManifest.xml entries")
			}
			manifest = entry
		}
	}
	if manifest == nil || !manifest.Mode().IsRegular() {
		return AppInfo{}, errors.New("APK has no regular AndroidManifest.xml")
	}
	if manifest.UncompressedSize64 > uint64(limit) {
		return AppInfo{}, errors.New("APK AndroidManifest.xml exceeds the inspection limit")
	}
	r, err := manifest.Open()
	if err != nil {
		return AppInfo{}, err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return AppInfo{}, fmt.Errorf("reading APK AndroidManifest.xml: %w", err)
	}
	if int64(len(b)) > limit {
		return AppInfo{}, errors.New("APK AndroidManifest.xml exceeds the inspection limit")
	}
	return ParseAPKManifest(b)
}

func safeAPKTitle(name string) string {
	return strings.TrimSuffix(name, filepath.Ext(name))
}

var androidPackage = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)*$`)

func ValidAndroidPackage(name string) bool {
	return len(name) <= 255 && androidPackage.MatchString(name)
}

const noXMLString = math.MaxUint32
const maxXMLToken = 2048

var errBinaryXML = errors.New("malformed binary AndroidManifest.xml")

func xml16(b []byte) int    { return int(binary.LittleEndian.Uint16(b)) }
func xml32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

func xmlChunk(b []byte) (kind, header, size int, ok bool) {
	if len(b) < 8 {
		return
	}
	kind, header, size = xml16(b), xml16(b[2:]), int(xml32(b[4:]))
	return kind, header, size, header >= 8 && header <= size && size <= len(b)
}

type apkStrings struct {
	offsets []byte
	data    []byte
	utf8    bool
}

func apkStringPool(b []byte, header int) (apkStrings, error) {
	if header < 28 {
		return apkStrings{}, errBinaryXML
	}
	count, styles := uint64(xml32(b[8:])), uint64(xml32(b[12:]))
	start, styleStart := int(xml32(b[20:])), int(xml32(b[24:]))
	if start > len(b) || uint64(header)+4*(count+styles) > uint64(start) ||
		(styleStart != 0 && (styleStart < start || styleStart > len(b))) {
		return apkStrings{}, errBinaryXML
	}
	end := len(b)
	if styleStart != 0 {
		end = styleStart
	}
	return apkStrings{b[header : header+int(4*count)], b[start:end], xml32(b[16:])&0x100 != 0}, nil
}

func (p apkStrings) get(index uint32) (string, error) {
	if index == noXMLString {
		return "", nil
	}
	if uint64(index)*4 >= uint64(len(p.offsets)) {
		return "", errBinaryXML
	}
	off := int(xml32(p.offsets[int(index)*4:]))
	if off < 0 || off >= len(p.data) {
		return "", errBinaryXML
	}
	b := p.data[off:]
	if p.utf8 {
		_, b = apkLength8(b)  // UTF-16 code units
		n, b := apkLength8(b) // UTF-8 bytes
		if n < 0 || n > maxXMLToken || n >= len(b) || b[n] != 0 || !utf8.Valid(b[:n]) {
			return "", errBinaryXML
		}
		return string(b[:n]), nil
	}
	if len(b) < 2 {
		return "", errBinaryXML
	}
	n, b := xml16(b), b[2:]
	if n&0x8000 != 0 {
		if len(b) < 2 {
			return "", errBinaryXML
		}
		n, b = (n&0x7fff)<<16|xml16(b), b[2:]
	}
	if n > maxXMLToken || n >= len(b)/2 || xml16(b[n*2:]) != 0 {
		return "", errBinaryXML
	}
	u := make([]uint16, n)
	for i := range u {
		u[i] = uint16(xml16(b[i*2:]))
	}
	return string(utf16.Decode(u)), nil
}

func apkLength8(b []byte) (int, []byte) {
	if len(b) == 0 || len(b) == 1 && b[0]&0x80 != 0 {
		return -1, nil
	}
	if b[0]&0x80 != 0 {
		return int(b[0]&0x7f)<<8 | int(b[1]), b[2:]
	}
	return int(b[0]), b[1:]
}

const androidXMLNamespace = "http://schemas.android.com/apk/res/android"

// ParseAPKManifest reads the package and optional literal label/version from Android's binary XML.
func ParseAPKManifest(b []byte) (AppInfo, error) {
	kind, header, size, ok := xmlChunk(b)
	if !ok || kind != 3 || size != len(b) {
		return AppInfo{}, errBinaryXML
	}
	info := AppInfo{Platform: "android"}
	var pool apkStrings
	var elements [][2]uint32
	root := false
	for b = b[header:]; len(b) != 0; {
		kind, header, size, ok = xmlChunk(b)
		if !ok {
			return AppInfo{}, errBinaryXML
		}
		chunk := b[:size]
		b = b[size:]
		switch kind {
		case 1:
			if pool.offsets != nil || root {
				return AppInfo{}, errBinaryXML
			}
			var err error
			pool, err = apkStringPool(chunk, header)
			if err != nil {
				return AppInfo{}, err
			}
		case 0x102: // start element
			node := chunk[header:]
			if header < 16 || len(node) < 20 || len(elements) >= 256 {
				return AppInfo{}, errBinaryXML
			}
			ns, name := xml32(node), xml32(node[4:])
			tag, err := pool.get(name)
			if err != nil || tag == "" || len(elements) == 0 && (root || tag != "manifest" || ns != noXMLString) {
				return AppInfo{}, errBinaryXML
			}
			start, stride, count := xml16(node[8:]), xml16(node[10:]), xml16(node[12:])
			if start < 20 || start > len(node) || stride < 20 || count > (len(node)-start)/stride {
				return AppInfo{}, errBinaryXML
			}
			if len(elements) == 0 || len(elements) == 1 && tag == "application" {
				if err := readAPKAttributes(&info, pool, node[start:], count, stride, len(elements) == 0); err != nil {
					return AppInfo{}, err
				}
			}
			elements = append(elements, [2]uint32{ns, name})
			root = true
		case 0x103: // end element
			node := chunk[header:]
			if header < 16 || len(node) < 8 || len(elements) == 0 ||
				elements[len(elements)-1] != [2]uint32{xml32(node), xml32(node[4:])} {
				return AppInfo{}, errBinaryXML
			}
			elements = elements[:len(elements)-1]
		}
	}
	if len(elements) != 0 || !root {
		return AppInfo{}, errBinaryXML
	}
	if !ValidAndroidPackage(info.BundleID) {
		return AppInfo{}, errors.New("AndroidManifest.xml has no valid package name")
	}
	return info, nil
}

func readAPKAttributes(info *AppInfo, pool apkStrings, attrs []byte, count, stride int, manifest bool) error {
	for i := 0; i < count; i++ {
		a := attrs[i*stride:]
		ns, err := pool.get(xml32(a))
		if err != nil {
			return err
		}
		name, err := pool.get(xml32(a[4:]))
		if err != nil || name == "" || xml16(a[12:]) != 8 {
			return errBinaryXML
		}
		var dest *string
		switch {
		case manifest && ns == "" && name == "package":
			if info.BundleID != "" {
				return errBinaryXML
			}
			dest = &info.BundleID
		case manifest && ns == androidXMLNamespace && name == "versionName":
			dest = &info.Version
		case !manifest && ns == androidXMLNamespace && name == "label":
			dest = &info.Title
		default:
			continue
		}
		ref := xml32(a[8:])
		if ref == noXMLString && a[15] == 3 { // TYPE_STRING
			ref = xml32(a[16:])
		}
		if ref == noXMLString || a[15] == 1 || a[15] == 2 { // a resource or theme reference
			continue
		}
		v, err := pool.get(ref)
		if err != nil {
			return err
		}
		if len(v) <= 255 && !strings.ContainsRune(v, 0) {
			*dest = v
		}
	}
	return nil
}
