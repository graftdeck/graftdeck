// Package redact masks secrets in text before it leaves Graftdeck (an export a person shares when something goes
// wrong): Graftdeck's own tokens and codes, credentials in headers, URLs, forms and JSON, private key blocks, e-mail
// addresses, and the server's home directory. It is pattern based and errs on the side of masking, while ordinary
// log text (error messages, session ids, digests, @2x asset names) stays as it was.
package redact

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"sort"
	"strings"
)

// Mask replaces a secret; a private key block becomes maskedKey.
const (
	Mask      = "[masked]"
	maskedKey = "[masked private key]"
)

// maxLine is the longest line masked as one piece. A longer line (a base64 blob) is masked in pieces cut after a space
// or a separator in its second half where there is one.
const maxLine = 1 << 20

// Rules says, in words, what is masked (an export's README lists it).
func Rules() []string {
	return []string{
		"Graftdeck tokens, sign-in, invitation, reset and authorization codes (gdk_, gdo_, gds_, gdi_, gdr_, gdx_) and the setup key",
		"Authorization headers and Bearer tokens, Cookie and Set-Cookie values",
		"password, token, secret, key and signature values in URLs, forms, JSON and key=value text",
		"private key blocks (BEGIN ... PRIVATE KEY)",
		"user names and passwords inside URLs (scheme://user:password@host), live screen link tokens (?t=)",
		"GitHub and GitLab tokens, AWS access key ids and JSON Web Tokens",
		"e-mail addresses are replaced with [email]",
		"the server's home directory in paths is replaced with ~",
	}
}

// Masker masks secrets. The zero value applies the pattern rules.
type Masker struct {
	literals [][]byte
	home     []byte
}

// MinLiteral is the shortest literal secret New masks, counted without spaces at either end: a shorter one would hit
// ordinary text. The secrets vault takes no shorter value (vault.MinValue).
const MinLiteral = 8

// New returns a masker that also masks each literal secret (shorter than MinLiteral: ignored). The longest are masked
// first, so a secret that starts another (an old value and the new one made from it) leaves none of the other behind.
func New(literals ...string) *Masker {
	m := &Masker{}
	for _, l := range literals {
		if l = strings.TrimSpace(l); len(l) >= MinLiteral {
			m.literals = append(m.literals, []byte(l))
		}
	}
	sort.SliceStable(m.literals, func(i, j int) bool { return len(m.literals[i]) > len(m.literals[j]) })
	return m
}

// WithHomeDir adds the server's home directory to the rules. A root or missing home has no user path to mask.
func (m Masker) WithHomeDir(home string) *Masker {
	m.home = nil
	if strings.HasPrefix(home, "/") {
		m.home = []byte(strings.TrimRight(home, "/"))
	}
	return &m
}

// String masks a piece of text (any number of lines).
func (m *Masker) String(s string) string {
	var b bytes.Buffer
	_, _ = m.Copy(context.Background(), &b, strings.NewReader(s))
	return b.String()
}

// Copy writes src to dst with every secret masked and returns how many bytes it read. It works line by line: a private
// key block that spans lines is masked whole (up to its END line, or to the end when there is none). It stops when ctx
// ends, returning ctx's error.
func (m *Masker) Copy(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	return m.CopyLines(ctx, dst, src, nil)
}

// CopyLines is Copy for the lines keep accepts (nil: all), judged before masking. Each kept line ends with a newline,
// so the lines of several files can follow each other. A line longer than maxLine reaches keep in pieces.
func (m *Masker) CopyLines(ctx context.Context, dst io.Writer, src io.Reader, keep func(line []byte) bool) (int64, error) {
	br := bufio.NewReaderSize(src, 64<<10)
	st := &stream{m: m}
	var line []byte
	var read int64
	for n := 0; ; n++ {
		if n%512 == 0 && ctx.Err() != nil {
			return read, ctx.Err()
		}
		chunk, err := br.ReadSlice('\n')
		read += int64(len(chunk))
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(line) < maxLine {
				continue
			}
			cut := cutAt(line)
			if werr := st.emit(dst, line[:cut], keep); werr != nil {
				return read, werr
			}
			line = append(line[:0], line[cut:]...)
			continue
		}
		if len(line) > 0 {
			if werr := st.emit(dst, line, keep); werr != nil {
				return read, werr
			}
			line = line[:0]
		}
		if errors.Is(err, io.EOF) {
			return read, nil
		}
		if err != nil {
			return read, err
		}
	}
}

// cutAt is where an over-long line is split: after the last separator in its second half, else at its end.
func cutAt(b []byte) int {
	if i := bytes.LastIndexAny(b, " \t,;&"); i >= len(b)/2 {
		return i + 1
	}
	return len(b)
}

// stream masks one file's lines in order: it remembers being inside a private key block.
type stream struct {
	m     *Masker
	inKey bool
	lower []byte
}

func (st *stream) emit(dst io.Writer, line []byte, keep func([]byte) bool) error {
	if keep != nil && !keep(line) {
		return nil
	}
	out := st.line(line)
	if keep != nil && len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	if len(out) == 0 {
		return nil
	}
	_, err := dst.Write(out)
	return err
}

var (
	pemBegin = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	pemEnd   = regexp.MustCompile(`-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	pemWhole = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----.*?-----END [A-Z0-9 ]*PRIVATE KEY(?: BLOCK)?-----`)
	// pemBody is a line inside a key block: base64, an encryption header or nothing
	pemBody = regexp.MustCompile(`^\s*(?:[A-Za-z0-9+/=]+|(?:Proc-Type|DEK-Info|Comment):.*)?\s*$`)
)

// line masks one line (or one piece of an over-long line), returning a new slice.
func (st *stream) line(b []byte) []byte {
	if st.inKey {
		if loc := pemEnd.FindIndex(b); loc != nil {
			st.inKey = false
			if b = b[loc[1]:]; len(bytes.TrimSpace(b)) == 0 {
				return nil
			}
		} else if pemBody.Match(b) {
			return nil // still inside the block
		} else {
			st.inKey = false // a block cut off without its END line: what follows is ordinary text
		}
	}
	if !bytes.Contains(b, []byte("PRIVATE KEY")) {
		return st.mask(b)
	}
	b = pemWhole.ReplaceAll(b, []byte(maskedKey))
	loc := pemBegin.FindIndex(b)
	if loc == nil {
		return st.mask(b)
	}
	rest := b[loc[1]:]
	out := append(st.mask(b[:loc[0]]), maskedKey...)
	if len(bytes.TrimSpace(rest)) == 0 { // the block goes on in the next lines
		st.inKey = true
		return append(out, '\n')
	}
	// a block cut off inside this line (a shortened log field): masked up to the end of the JSON string it is in, or
	// of the line
	return append(out, st.mask(rest[stringEnd(rest):])...)
}

// stringEnd is where the JSON string b is inside ends (its unescaped closing quote), or len(b) without one.
func stringEnd(b []byte) int {
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i
		case '\n':
			return i
		}
	}
	return len(b)
}

// keyWords end the names of fields whose values are secrets (case does not matter): password, api_key, X-Auth-Token...
const keyWords = `(?:password|passwd|passphrase|secret|token|api[_-]?key|access[_-]?key|secret[_-]?key|private[_-]?key|setup[_-]?key|signing[_-]?key|client[_-]?key|code[_-]?verifier|credentials?|signature|authorization|cookie)`

// keyName is a field name whose value is masked. A field named just "key" keeps a value that is a key press (see
// keyValue): "key" is also the Android key tool's argument (key=Home).
const keyName = `[A-Za-z0-9_.-]*` + keyWords + `|key|sig`

// amp is & as json.Marshal writes it inside a string (device tool arguments: open_url's address).
const amp = `\\u0026`

var (
	urlCreds = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{1,15}://)[^/?#\s"'<>\\]+@`)
	linkT    = regexp.MustCompile(`((?:[?&]|` + amp + `)t=)[^&\s"'#\\]+`)
	authz    = regexp.MustCompile(`(?i)\b((?:proxy-)?authorization["']?\s*[:=]\s*\[?["']?)((?:bearer|basic|digest|token|negotiate|bot)\s+)?[^\s"'\\,;\[\]]+`)
	bearer   = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	cookie   = regexp.MustCompile(`(?i)\b((?:set-)?cookie["']?\s*:\s*\[?["']?)[^\r\n"\\\]]+`)
	// "password": "…" in JSON, and \"password\": \"…\" in JSON inside a JSON string (a log line's field)
	jsonKV    = regexp.MustCompile(`(?i)("(?:` + keyName + `)"\s*:\s*")((?:[^"\\]|\\.)+)"`)
	jsonEscKV = regexp.MustCompile(`(?i)(\\"(?:` + keyName + `)\\"\s*:\s*\\")((?:[^"\\]|\\[^"])+)\\"`)
	// password=… in URLs (& also as &), forms, command lines and key=value logs, quoted values too (password="…",
	// password=\"…\"). In a JSON line a bare " ends the string the text is in, so there a quoted value holds no space
	// or JSON punctuation (plainKV); in other text it goes to its closing quote (plainKVText).
	plainKV     = kvRule(`"[^"\\\s,:{}\[\]]+"|'[^'\\\s]+'`)
	plainKVText = kvRule(`"[^"\n]*"|'[^'\n]*'`)
	prefixed    = regexp.MustCompile(`\b(?:gd[kosirx]_[0-9a-f]{8,}|tmp_[0-9a-f]{48}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|glpat-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,})`)
	email       = regexp.MustCompile(`[A-Za-z0-9._%+-]+@(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\.)+[A-Za-z]{2,}\b`)
	scale       = regexp.MustCompile(`^\d+(?:\.\d+)?x\.`)
	keyPress    = regexp.MustCompile(`^(?:[A-Za-z_]+|[0-9]{1,3})$`)
)

// kvRule matches name=value with a secret's name; quoted are the quoted value forms besides \"…\".
func kvRule(quoted string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_.-]|` + amp + `)(` + keyName + `)=(\\"(?:[^"\\]|\\[^"])*\\"|` + quoted + `|[^\s&"',;<>)\]}\\]+)`)
}

// fileTLDs are file extensions that follow an @ in names that are not addresses (Icon@2x.png is caught by scale).
var fileTLDs = map[string]bool{"png": true, "jpg": true, "jpeg": true, "gif": true, "heic": true, "webp": true, "pdf": true,
	"json": true, "jsonl": true, "txt": true, "log": true, "swift": true, "plist": true, "xml": true, "nib": true, "xib": true,
	"car": true, "strings": true, "storyboard": true, "mp4": true, "mov": true, "zip": true, "ipa": true, "xcresult": true}

func (st *stream) mask(b []byte) []byte {
	out := append([]byte(nil), b...)
	if len(st.m.home) > 0 {
		out = maskHome(out, st.m.home)
	}
	st.lower = asciiLower(st.lower[:0], out)
	low := st.lower
	has := func(s string) bool { return bytes.Contains(low, []byte(s)) }
	if has("://") && has("@") {
		out = urlCreds.ReplaceAll(out, []byte("${1}"+Mask+"@"))
	}
	if has("t=") && (bytes.ContainsAny(low, "?&") || has(`&`)) {
		out = linkT.ReplaceAll(out, []byte("${1}"+Mask))
	}
	if has("authorization") {
		out = authz.ReplaceAll(out, []byte("${1}${2}"+Mask))
	}
	if has("bearer") {
		out = bearer.ReplaceAll(out, []byte("${1}"+Mask))
	}
	if has("cookie") {
		out = cookie.ReplaceAll(out, []byte("${1}"+Mask))
	}
	if has("pass") || has("secret") || has("token") || has("key") || has("credential") || has("sig") || has("authoriz") || has("cookie") || has("verifier") {
		if has(`"`) {
			out = replaceKV(jsonKV, out, 1, 2, `"`)
			out = replaceKV(jsonEscKV, out, 1, 2, `\"`)
		}
		if has("=") {
			re := plainKVText
			if t := bytes.TrimLeft(b, " \t"); len(t) > 0 && (t[0] == '{' || t[0] == '[') {
				re = plainKV
			}
			out = replacePlainKV(re, out)
		}
	}
	if has("@") {
		out = email.ReplaceAllFunc(out, maskEmail)
	}
	if has("gd") || has("tmp_") || has("gh") || has("glpat-") || has("akia") || has("eyj") {
		out = prefixed.ReplaceAll(out, []byte(Mask))
	}
	for _, l := range st.m.literals {
		out = bytes.ReplaceAll(out, l, []byte(Mask))
	}
	return out
}

// maskHome treats the home as a whole path prefix, so sibling directories and nested lookalikes stay intact.
func maskHome(b, home []byte) []byte {
	out := b[:0]
	for start := 0; ; {
		i := bytes.Index(b[start:], home)
		if i < 0 {
			return append(out, b[start:]...)
		}
		i += start
		end := i + len(home)
		if (i == 0 || strings.IndexByte(" \t\r\n\"'`=:([{<,;", b[i-1]) >= 0) &&
			(end == len(b) || strings.IndexByte("/\r\n\"'`", b[end]) >= 0) {
			out = append(append(out, b[start:i]...), '~')
		} else {
			out = append(out, b[start:end]...)
		}
		start = end
	}
}

// replaceKV masks group val of each match of re, keeping group head and the closing quote.
func replaceKV(re *regexp.Regexp, b []byte, head, val int, closing string) []byte {
	idx := re.FindAllSubmatchIndex(b, -1)
	if idx == nil {
		return b
	}
	out := make([]byte, 0, len(b))
	last := 0
	for _, x := range idx {
		name := b[x[2*head]:x[2*head+1]]
		value := b[x[2*val]:x[2*val+1]]
		out = append(out, b[last:x[0]]...)
		if keyValue(keyOf(name), value) {
			out = append(append(append(out, name...), Mask...), closing...)
		} else {
			out = append(out, b[x[0]:x[1]]...)
		}
		last = x[1]
	}
	return append(out, b[last:]...)
}

func replacePlainKV(re *regexp.Regexp, b []byte) []byte {
	idx := re.FindAllSubmatchIndex(b, -1)
	if idx == nil {
		return b
	}
	out := make([]byte, 0, len(b))
	last := 0
	for _, x := range idx {
		name, value := b[x[4]:x[5]], b[x[6]:x[7]]
		out = append(out, b[last:x[0]]...)
		if keyValue(string(name), value) {
			out = append(append(append(append(out, b[x[2]:x[3]]...), name...), '='), Mask...)
		} else {
			out = append(out, b[x[0]:x[1]]...)
		}
		last = x[1]
	}
	return append(out, b[last:]...)
}

// keyOf is the field name inside a JSON key match's head (`"api_key": "` or `\"api_key\":\"`).
func keyOf(head []byte) string {
	s := strings.TrimLeft(string(head), `\"`)
	if i := strings.IndexAny(s, `\"`); i >= 0 {
		s = s[:i]
	}
	return s
}

// keyValue says whether a field's value is masked: always, except a field named just "key" holding a key press (Home,
// KEYCODE_ENTER, 66).
func keyValue(name string, value []byte) bool {
	return !strings.EqualFold(name, "key") || !keyPress.Match(bytes.Trim(value, `\"'`))
}

func maskEmail(m []byte) []byte {
	at := bytes.IndexByte(m, '@')
	domain := m[at+1:]
	tld := domain[bytes.LastIndexByte(domain, '.')+1:]
	if scale.Match(domain) || fileTLDs[strings.ToLower(string(tld))] {
		return m
	}
	return []byte("[email]")
}

func asciiLower(dst, b []byte) []byte {
	for _, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		dst = append(dst, c)
	}
	return dst
}
