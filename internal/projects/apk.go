package projects

import (
	"archive/zip"
	"bufio"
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

// APKs can have tens of thousands of files. Bound directory parsing and the
// ZIP reader's upfront allocation independently of the size of the APK.
const (
	maxAPKEntries        = 50_000
	maxAPKDirectoryBytes = 16 << 20
)

func (r *apkReadBudget) checkDirectory(size int64) error {
	const (
		endSize     = 22
		locatorSize = 20
		zip64Size   = 56
		entrySize   = 46
	)
	le := binary.LittleEndian
	tail := make([]byte, min(size, 65*1024))
	if _, err := r.ReaderAt.ReadAt(tail, size-int64(len(tail))); err != nil {
		return err
	}
	i := len(tail) - endSize
	for i >= 0 && le.Uint32(tail[i:]) != 0x06054b50 {
		i--
	}
	if i < 0 || int(le.Uint16(tail[i+20:])) != len(tail)-i-endSize {
		return zip.ErrFormat
	}
	end := tail[i:]
	if le.Uint32(end[4:]) != 0 { // APKs occupy a single disk.
		return zip.ErrFormat
	}
	diskCount := uint64(le.Uint16(end[8:]))
	count := uint64(le.Uint16(end[10:]))
	dirSize := uint64(le.Uint32(end[12:]))
	dirOffset := uint64(le.Uint32(end[16:]))
	dirEnd := uint64(size-int64(len(tail))) + uint64(i)
	hasZIP64Fields := count == math.MaxUint16 || dirSize == math.MaxUint32 || dirOffset == math.MaxUint32
	var locator [locatorSize]byte
	if dirEnd >= locatorSize {
		if _, err := r.ReaderAt.ReadAt(locator[:], int64(dirEnd-locatorSize)); err != nil {
			return err
		}
	}
	if le.Uint32(locator[:]) == 0x07064b50 {
		locOffset := dirEnd - locatorSize
		recordOffset := le.Uint64(locator[8:])
		if le.Uint32(locator[4:]) != 0 || le.Uint32(locator[16:]) != 1 ||
			locOffset < zip64Size || recordOffset > locOffset-zip64Size {
			return zip.ErrFormat
		}
		var record [zip64Size]byte
		if _, err := r.ReaderAt.ReadAt(record[:], int64(recordOffset)); err != nil {
			return err
		}
		if le.Uint32(record[:]) != 0x06064b50 || le.Uint64(record[4:]) != locOffset-recordOffset-12 ||
			le.Uint64(record[16:]) != 0 || le.Uint64(record[24:]) != le.Uint64(record[32:]) {
			return zip.ErrFormat
		}
		zip64Count, zip64DirSize, zip64DirOffset := le.Uint64(record[32:]), le.Uint64(record[40:]), le.Uint64(record[48:])
		if diskCount != math.MaxUint16 && diskCount != zip64Count ||
			count != math.MaxUint16 && count != zip64Count ||
			dirSize != math.MaxUint32 && dirSize != zip64DirSize ||
			dirOffset != math.MaxUint32 && dirOffset != zip64DirOffset {
			return zip.ErrFormat
		}
		count, dirSize, dirOffset = zip64Count, zip64DirSize, zip64DirOffset
		if !hasZIP64Fields {
			// Some writers emit ZIP64 records even when the classic fields
			// fit. Mark the count in the reader's view so archive/zip uses
			// the same directory end we validated.
			r.zip64CountOffset = int64(dirEnd) + 10
		}
		dirEnd = recordOffset
	} else if hasZIP64Fields || diskCount != count {
		return zip.ErrFormat
	}
	if count > maxAPKEntries || dirSize > maxAPKDirectoryBytes {
		return errors.New("APK ZIP central directory exceeds the inspection limit")
	}
	if dirOffset > dirEnd || dirSize != dirEnd-dirOffset || count > dirSize/entrySize {
		return zip.ErrFormat
	}

	// archive/zip scans past the declared count and compares only its low 16
	// bits. Verify the actual directory ends within the same entry budget.
	directory := bufio.NewReader(io.NewSectionReader(r.ReaderAt, int64(dirOffset), int64(dirSize)))
	var entry [entrySize]byte
	for range count {
		if _, err := io.ReadFull(directory, entry[:]); err != nil || le.Uint32(entry[:]) != 0x02014b50 {
			return zip.ErrFormat
		}
		extra := int(le.Uint16(entry[28:])) + int(le.Uint16(entry[30:])) + int(le.Uint16(entry[32:]))
		if _, err := directory.Discard(extra); err != nil {
			return zip.ErrFormat
		}
		dirSize -= uint64(entrySize + extra)
	}
	if dirSize != 0 {
		return zip.ErrFormat
	}
	return nil
}

type apkReadBudget struct {
	io.ReaderAt
	left             int64
	zip64CountOffset int64
}

func (r *apkReadBudget) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) > r.left {
		return 0, errors.New("APK ZIP inspection exceeds its read limit")
	}
	n, err := r.ReaderAt.ReadAt(p, off)
	r.left -= int64(n)
	if r.zip64CountOffset != 0 {
		for i := range int64(2) {
			if index := r.zip64CountOffset - off + i; index >= 0 && index < int64(n) {
				p[index] = 0xff
			}
		}
	}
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
	reader := &apkReadBudget{ReaderAt: f, left: 32<<20 + limit}
	if err := reader.checkDirectory(info.Size()); err != nil {
		return AppInfo{}, fmt.Errorf("invalid APK ZIP: %w", err)
	}
	z, err := zip.NewReader(reader, info.Size())
	if err != nil {
		return AppInfo{}, fmt.Errorf("invalid APK ZIP: %w", err)
	}
	if len(z.File) > maxAPKEntries {
		return AppInfo{}, errors.New("APK ZIP central directory exceeds the inspection limit")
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
var errAPKStringBudget = errors.New("APK AndroidManifest.xml exceeds the string decoding budget")

func xml16(b []byte) int    { return int(binary.LittleEndian.Uint16(b)) }
func xml32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

func xmlChunk(b []byte) (kind, header, size int, ok bool) {
	if len(b) < 8 {
		return
	}
	n := uint64(xml32(b[4:]))
	if n > uint64(len(b)) {
		return
	}
	kind, header, size = xml16(b), xml16(b[2:]), int(n)
	return kind, header, size, header >= 8 && header <= size
}

type apkStrings struct {
	offsets []byte
	data    []byte
	utf8    bool
	left    uint64
}

func apkStringPool(b []byte, header int) (apkStrings, error) {
	if header < 28 {
		return apkStrings{}, errBinaryXML
	}
	count, styles := uint64(xml32(b[8:])), uint64(xml32(b[12:]))
	start, styleStart := uint64(xml32(b[20:])), uint64(xml32(b[24:]))
	tableEnd := uint64(header) + 4*(count+styles)
	if start > uint64(len(b)) || tableEnd > start ||
		(styleStart != 0 && (styleStart < start || styleStart > uint64(len(b)))) {
		return apkStrings{}, errBinaryXML
	}
	end := len(b)
	if styleStart != 0 {
		end = int(styleStart)
	}
	return apkStrings{offsets: b[header:int(uint64(header)+4*count)], data: b[int(start):end], utf8: xml32(b[16:])&0x100 != 0}, nil
}

func (p *apkStrings) spend(n int) bool {
	if uint64(n) > p.left {
		return false
	}
	p.left -= uint64(n)
	return true
}

func (p *apkStrings) get(index uint32) (string, error) {
	if index == noXMLString {
		return "", nil
	}
	slot := uint64(index) * 4
	if slot+4 > uint64(len(p.offsets)) {
		return "", errBinaryXML
	}
	off := uint64(xml32(p.offsets[int(slot):]))
	if off >= uint64(len(p.data)) {
		return "", errBinaryXML
	}
	b := p.data[int(off):]
	if p.utf8 {
		_, b = apkLength8(b)  // UTF-16 code units
		n, b := apkLength8(b) // UTF-8 bytes
		if n < 0 || n > maxXMLToken || n >= len(b) || b[n] != 0 {
			return "", errBinaryXML
		}
		if !p.spend(n) {
			return "", errAPKStringBudget
		}
		if !utf8.Valid(b[:n]) {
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
	if !p.spend(n * 2) {
		return "", errAPKStringBudget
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
	// Charge source bytes on every lookup, including repeated references.
	decodeBudget := 4 * uint64(len(b))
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
			pool.left = decodeBudget
		case 0x102: // start element
			node := chunk[header:]
			if header < 16 || len(node) < 20 || len(elements) >= 256 {
				return AppInfo{}, errBinaryXML
			}
			ns, name := xml32(node), xml32(node[4:])
			tag, err := pool.get(name)
			if err != nil {
				return AppInfo{}, err
			}
			if tag == "" || len(elements) == 0 && (root || tag != "manifest" || ns != noXMLString) {
				return AppInfo{}, errBinaryXML
			}
			start, stride, count := xml16(node[8:]), xml16(node[10:]), xml16(node[12:])
			if start < 20 || start > len(node) || stride < 20 || count > (len(node)-start)/stride {
				return AppInfo{}, errBinaryXML
			}
			if len(elements) == 0 || len(elements) == 1 && tag == "application" {
				if err := readAPKAttributes(&info, &pool, node[start:], count, stride, len(elements) == 0); err != nil {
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

func readAPKAttributes(info *AppInfo, pool *apkStrings, attrs []byte, count, stride int, manifest bool) error {
	for i := 0; i < count; i++ {
		a := attrs[i*stride:]
		ns, err := pool.get(xml32(a))
		if err != nil {
			return err
		}
		name, err := pool.get(xml32(a[4:]))
		if err != nil {
			return err
		}
		if name == "" || xml16(a[12:]) != 8 {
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
