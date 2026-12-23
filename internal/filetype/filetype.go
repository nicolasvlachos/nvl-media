// Package filetype identifies files from their bytes and checks that names match.
package filetype

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Type is a registered format. It has the same fields as media.FileType.
type Type struct {
	MIME       string
	Extensions []string
	Match      func(header []byte) bool
}

const (
	mimeMP4, mimeM4A, mimeWebM, mimeMOV = "video/mp4", "audio/mp4", "video/webm", "video/quicktime"
	mimeZIP, mimePDF                    = "application/zip", "application/pdf"
	mimeText, mimeCSV                   = "text/plain", "text/csv"
	mimeGIF, mimeHEIC                   = "image/gif", "image/heic"

	officeXML    = "application/vnd.openxmlformats-officedocument."
	openDocument = "application/vnd.oasis.opendocument."
	// Not a registrable type, so that no slot can accept documents with macros.
	mimeMacros = "macro-enabled document"
)

var builtInTypes = map[string][]string{
	"image/jpeg": {"jpg", "jpeg"}, "image/png": {"png"}, mimeGIF: {"gif"}, "image/webp": {"webp"}, "image/avif": {"avif"}, mimeHEIC: {"heic", "heif"},
	mimeMP4: {"mp4", "m4v"}, mimeWebM: {"webm"}, mimeMOV: {"mov"},
	"audio/mpeg": {"mp3"}, mimeM4A: {"m4a"}, "audio/wav": {"wav"}, "audio/ogg": {"ogg", "oga", "opus"}, "audio/flac": {"flac"},
	mimePDF: {"pdf"}, mimeText: {"txt"}, mimeCSV: {"csv"}, mimeZIP: {"zip"},
	officeXML + "wordprocessingml.document":   {"docx"},
	officeXML + "spreadsheetml.sheet":         {"xlsx"},
	officeXML + "presentationml.presentation": {"pptx"},
	openDocument + "text":                     {"odt"},
	openDocument + "spreadsheet":              {"ods"},
	openDocument + "presentation":             {"odp"},
}

var (
	mimePattern      = regexp.MustCompile(`^(application|audio|font|image|model|text|video)/[a-z0-9][a-z0-9.+-]{0,99}$`)
	extensionPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,15}$`)
	// Browsers can run these even when a download header is missing.
	activeTypes = []string{"text/html", "text/javascript", "application/javascript", "application/xhtml+xml", "text/xml", "application/xml", "image/svg+xml", "image/svg"}
)

// Set holds the built-in formats and the registered ones.
type Set struct {
	extensions map[string][]string
	custom     []Type
}

// New checks the registered formats and adds them to the built-in ones.
func New(custom []Type) (Set, error) {
	t := Set{extensions: maps.Clone(builtInTypes)}
	used := map[string]bool{}
	for _, extensions := range builtInTypes {
		for _, v := range extensions {
			used[v] = true
		}
	}
	for _, c := range custom {
		bad := fmt.Errorf("file type %q", c.MIME)
		if c.Match == nil || len(c.Extensions) == 0 || !mimePattern.MatchString(c.MIME) || slices.Contains(activeTypes, c.MIME) || t.extensions[c.MIME] != nil {
			return t, bad
		}
		for _, v := range c.Extensions {
			if !extensionPattern.MatchString(v) || used[v] || !ValidFilename("file."+v) {
				return t, bad
			}
			used[v] = true
		}
		c.Extensions = slices.Clone(c.Extensions)
		t.extensions[c.MIME] = c.Extensions
		t.custom = append(t.custom, c)
	}
	return t, nil
}

// NameExtension returns the lowercase extension of a filename without its dot.
func NameExtension(name string) string {
	return strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
}

// Extension returns the stored extension, or "" for an unknown type.
func (t Set) Extension(mime string) string {
	if v := t.extensions[mime]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// ValidName also accepts a name without an extension.
func (t Set) ValidName(name, mime string) bool {
	provided := NameExtension(name)
	return ValidFilename(name) && t.Extension(mime) != "" && (provided == "" || slices.Contains(t.extensions[mime], provided))
}

// Detect identifies the format from its bytes. The filename only selects
// between formats that share the same bytes, such as CSV and plain text.
func (t Set) Detect(name string, f io.ReaderAt, size int64) (string, error) {
	header := make([]byte, min(size, 512))
	if _, err := f.ReadAt(header, 0); err != nil && err != io.EOF {
		return "", err
	}
	mime, provided := DetectMIME(header), NameExtension(name)
	if !slices.Contains(activeTypes, mime) {
		for _, c := range t.custom {
			if slices.Contains(c.Extensions, provided) && c.Match(slices.Clone(header)) {
				return c.MIME, nil
			}
		}
	}
	switch {
	case mime == mimeText && provided == "csv":
		return mimeCSV, nil
	case mime == mimeMP4 && provided == "m4a":
		return mimeM4A, nil
	case mime == mimeZIP && provided != "zip":
		return documentType(header, f, size)
	}
	return mime, nil
}

// DetectMIME identifies a format from its first bytes alone.
func DetectMIME(b []byte) string {
	at := func(i int, s string) bool { return len(b) >= i && bytes.HasPrefix(b[i:], []byte(s)) }
	switch {
	case at(4, "ftyp") && len(b) >= 12:
		// These are ISO-BMFF major brands. The content scanner and processor
		// still validate the actual bytes, not just this signature.
		switch brand := string(b[8:12]); brand {
		case "avif", "avis":
			return "image/avif"
		case "heic", "heix", "heim", "heis":
			return mimeHEIC
		case "mif1":
			// A generic image. The compatible brands name its codec.
			end := min(len(b), int(binary.BigEndian.Uint32(b)))
			for i := 16; i+4 <= end; i += 4 {
				switch string(b[i : i+4]) {
				case "avif":
					return "image/avif"
				case "heic", "heix":
					return mimeHEIC
				}
			}
		case "qt  ":
			return mimeMOV
		case "M4A ", "M4B ":
			return mimeM4A
		case "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "iso7", "iso8", "iso9", "mp41", "mp42", "avc1", "dash", "M4V ", "MSNV":
			return mimeMP4
		}
		return "application/octet-stream"
	case at(0, "\x1a\x45\xdf\xa3"):
		// WebM and Matroska share this signature and differ in the DocType.
		if bytes.Contains(b[:min(len(b), 64)], []byte("\x42\x82\x84webm")) {
			return mimeWebM
		}
		return "application/octet-stream"
	case at(0, "OggS"):
		// The identification header follows a one-segment page header.
		if at(28, "\x01vorbis") || at(28, "OpusHead") || at(28, "Speex   ") || at(28, "\x7fFLAC") {
			return "audio/ogg"
		}
		return "application/octet-stream"
	case at(0, "fLaC"):
		return "audio/flac"
	case len(b) >= 4 && b[0] == 0xff && (b[1] == 0xfb || b[1] == 0xfa || b[1] == 0xf3 || b[1] == 0xf2) && b[2]>>4 != 0 && b[2]>>4 != 15:
		return "audio/mpeg"
	}
	mime, _, _ := strings.Cut(http.DetectContentType(b), ";")
	if mime == "audio/wave" {
		return "audio/wav"
	}
	return mime
}

// documentType recognises Office and OpenDocument files by the names in the
// ZIP directory. It never decompresses an entry.
func documentType(header []byte, f io.ReaderAt, size int64) (string, error) {
	names, err := zipNames(f, size)
	if err != nil || names == nil {
		return mimeZIP, err
	}
	has := func(prefix, suffix string) bool {
		return slices.ContainsFunc(names, func(v string) bool { return strings.HasPrefix(v, prefix) && strings.HasSuffix(v, suffix) })
	}
	mime := mimeZIP
	if has("[Content_Types].xml", "") {
		switch {
		case has("word/document", ".xml"):
			mime = officeXML + "wordprocessingml.document"
		case has("xl/workbook", ".xml"):
			mime = officeXML + "spreadsheetml.sheet"
		case has("ppt/presentation", ".xml"):
			mime = officeXML + "presentationml.presentation"
		}
	} else if len(header) > 38 && string(header[30:38]) == "mimetype" {
		for _, kind := range []string{"text", "spreadsheet", "presentation"} {
			if bytes.HasPrefix(header[38:], []byte(openDocument+kind)) && !bytes.HasPrefix(header[38+len(openDocument+kind):], []byte("-")) {
				mime = openDocument + kind
			}
		}
	}
	if mime != mimeZIP && (has("Basic/", "") || strings.HasPrefix(mime, openDocument) && has("Scripts/", "") || slices.ContainsFunc(names, func(v string) bool { return strings.HasSuffix(strings.ToLower(v), "vbaproject.bin") })) {
		return mimeMacros, nil
	}
	return mime, nil
}

// zipNames reads the central directory without archive/zip, whose memory use
// grows with a directory that the uploader controls. It returns nil when the
// directory is missing, malformed or larger than any normal document needs.
func zipNames(f io.ReaderAt, size int64) ([]string, error) {
	const endSize, entrySize, maxDirectory = 22, 46, 4 << 20
	tail := make([]byte, min(size, endSize+1<<16))
	if _, err := f.ReadAt(tail, size-int64(len(tail))); err != nil && err != io.EOF {
		return nil, err
	}
	end := len(tail) - endSize
	for ; end >= 0; end-- {
		if string(tail[end:end+4]) == "PK\x05\x06" && end+endSize+int(binary.LittleEndian.Uint16(tail[end+20:])) == len(tail) {
			break
		}
	}
	if end < 0 {
		return nil, nil
	}
	length := int64(binary.LittleEndian.Uint32(tail[end+12:]))
	start := size - int64(len(tail)) + int64(end) - length
	if length < entrySize || length > maxDirectory || start < 0 {
		return nil, nil
	}
	directory := make([]byte, length)
	if _, err := f.ReadAt(directory, start); err != nil && err != io.EOF {
		return nil, err
	}
	names := []string{}
	for b := directory; len(b) > 0; {
		if len(b) < entrySize || string(b[:4]) != "PK\x01\x02" {
			return nil, nil
		}
		name := int(binary.LittleEndian.Uint16(b[28:]))
		next := entrySize + name + int(binary.LittleEndian.Uint16(b[30:])) + int(binary.LittleEndian.Uint16(b[32:]))
		if next > len(b) {
			return nil, nil
		}
		names = append(names, string(b[entrySize:entrySize+name]))
		b = b[next:]
	}
	return names, nil
}

// FitName gives a server-supplied name the extension of the actual content.
func (t Set) FitName(name, mime string) string {
	stem, provided := name, NameExtension(name)
	if provided != "" {
		stem = name[:len(name)-len(provided)-1]
	}
	if stem == "" {
		stem = "download"
	} else if provided != "" && t.ValidName(name, mime) {
		return name
	}
	if fitted := stem + "." + t.Extension(mime); t.ValidName(fitted, mime) {
		return fitted
	}
	return "download." + t.Extension(mime)
}

// ValidFilename rejects paths and any segment that a server could execute.
func ValidFilename(name string) bool {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) || strings.ContainsAny(name, "/\\\x00\r\n") || name == "." || name == ".." {
		return false
	}
	for _, part := range strings.Split(strings.ToLower(name), ".")[1:] {
		switch part {
		case "php", "phtml", "phar", "exe", "js", "html", "htm", "svg", "sh", "bat", "cmd", "cgi", "jsp", "aspx":
			return false
		}
	}
	return true
}
