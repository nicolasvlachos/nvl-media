package uploads_test

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/nicolasvlachos/nvl-media/media"
)

// archive writes the named entries in order. The first one is stored
// uncompressed, as OpenDocument requires for its mimetype entry.
func archive(t *testing.T, names ...string) string {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i, name := range names {
		name, body, _ := strings.Cut(name, "=")
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		if i == 0 {
			h.Method = zip.Store
		}
		f, e := w.CreateHeader(h)
		if e == nil {
			_, e = io.WriteString(f, body)
		}
		if e != nil {
			t.Fatal(e)
		}
	}
	if e := w.Close(); e != nil {
		t.Fatal(e)
	}
	return b.String()
}
func ftyp(brand string) string { return "\x00\x00\x00\x18ftyp" + brand + "\x00\x00\x00\x00isommp42" }

const (
	docx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	xlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	pptx = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	odt  = "application/vnd.oasis.opendocument.text"
	ods  = "application/vnd.oasis.opendocument.spreadsheet"
	odp  = "application/vnd.oasis.opendocument.presentation"
)

// brands is an image container whose major brand does not name the codec.
func brands(major string, compatible ...string) string {
	return "\x00\x00\x00" + string(rune(16+4*len(compatible))) + "ftyp" + major + "\x00\x00\x00\x00" + strings.Join(compatible, "")
}

func fileService(t *testing.T, types []media.FileType, mimes ...string) *media.Service {
	t.Helper()
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		c.Types = types
		c.Slots["user"] = []media.Slot{{Name: "files", Disk: "private", Visibility: media.Private, MaxBytes: 1 << 20, MIMEs: mimes}}
	})
	return s
}

func TestBuiltInFileTypes(t *testing.T) {
	all := []string{"video/mp4", "video/webm", "video/quicktime", "audio/mpeg", "audio/mp4", "audio/wav", "audio/ogg", "audio/flac",
		"text/csv", "text/plain", "application/zip", "application/pdf", docx, xlsx, pptx, odt, ods, odp}
	s := fileService(t, nil, all...)
	const types = "[Content_Types].xml"
	webm := "\x1a\x45\xdf\xa3\x9fB\x86\x81\x01B\xf7\x81\x01B\xf2\x81\x04B\xf3\x81\x08B\x82\x84webm"
	for _, c := range []struct{ name, body, mime string }{
		{"clip.mp4", ftyp("isom"), "video/mp4"}, {"clip.m4v", ftyp("M4V "), "video/mp4"},
		{"clip.webm", webm, "video/webm"}, {"clip.mov", ftyp("qt  "), "video/quicktime"},
		{"song.mp3", "ID3\x04\x00\x00", "audio/mpeg"}, {"raw.mp3", "\xff\xfb\x90\x64\x00", "audio/mpeg"},
		{"song.m4a", ftyp("M4A "), "audio/mp4"}, {"other.m4a", ftyp("isom"), "audio/mp4"},
		{"song.wav", "RIFF\x24\x00\x00\x00WAVEfmt ", "audio/wav"}, {"song.flac", "fLaC\x00\x00\x00\x22", "audio/flac"},
		{"song.ogg", "OggS\x00\x02" + strings.Repeat("\x00", 22) + "\x01vorbis", "audio/ogg"},
		{"talk.opus", "OggS\x00\x02" + strings.Repeat("\x00", 22) + "OpusHead", "audio/ogg"},
		{"rows.csv", "a,b\n1,2\n", "text/csv"}, {"note.txt", "a,b\n1,2\n", "text/plain"}, {"note", "plain words", "text/plain"},
		{"pack.zip", archive(t, "a.txt=x"), "application/zip"}, {"named.zip", archive(t, types, "word/document.xml"), "application/zip"},
		{"letter.docx", archive(t, types, "_rels/.rels", "word/document.xml"), docx},
		{"online.docx", archive(t, "word/document2.xml", types), docx},
		{"sheet.xlsx", archive(t, types, "xl/workbook.xml"), xlsx}, {"deck.pptx", archive(t, types, "ppt/presentation.xml"), pptx},
		{"letter", archive(t, types, "word/document.xml"), docx},
		{"letter.odt", archive(t, "mimetype="+odt, "content.xml"), odt}, {"sheet.ods", archive(t, "mimetype="+ods), ods},
		{"deck.odp", archive(t, "mimetype="+odp), odp},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, e := s.Upload(ctx, actor, media.UploadInput{Owner: user, Slot: "files", Filename: c.name, Body: strings.NewReader(c.body)})
			if e != nil || a.MIME != c.mime {
				t.Fatal(a.MIME, e)
			}
		})
	}
}

func TestFileTypeMismatchesAreRejected(t *testing.T) {
	const types = "[Content_Types].xml"
	s := fileService(t, nil, "video/mp4", "video/webm", "audio/mp4", "audio/mpeg", "text/plain", "text/csv", "application/zip", docx, xlsx, odt)
	large := archive(t, types, "word/document.xml")
	// Claim a directory far larger than the inspection budget.
	huge := []byte(large)
	binary.LittleEndian.PutUint32(huge[len(huge)-10:], 1<<30)
	for name, body := range map[string]string{
		"macro.docx":   archive(t, types, "word/document.xml", "word/vbaProject.bin"),
		"basic.odt":    archive(t, "mimetype="+odt, "content.xml", "Basic/Standard/a.xml"),
		"python.odt":   archive(t, "mimetype="+odt, "content.xml", "Scripts/python/a.py"),
		"binary.xlsx":  archive(t, types, "xl/workbook.bin"),
		"sheet.docx":   archive(t, types, "xl/workbook.xml"),
		"plain.docx":   archive(t, "a.txt=x"),
		"huge.docx":    string(huge),
		"matroska.mp4": "\x1a\x45\xdf\xa3\x9fB\x82\x88matroska",
		"mkv.webm":     "\x1a\x45\xdf\xa3\x9fB\x82\x88matroska",
		"video.mp3":    ftyp("isom"),
		"song.mp4":     ftyp("M4A "),
		"image.csv":    "\x89PNG\r\n\x1a\n",
		"page.csv":     "<html><script>alert(1)</script>",
		"old.doc":      "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1",
		"run.sh.txt":   "echo",
	} {
		t.Run(name, func(t *testing.T) {
			if _, e := s.Upload(ctx, actor, media.UploadInput{Owner: user, Slot: "files", Filename: name, Body: strings.NewReader(body)}); !errors.Is(e, media.ErrInvalid) {
				t.Fatal(e)
			}
		})
	}
	// An allowed format still has to be registered for its slot.
	if _, e := s.Upload(ctx, actor, media.UploadInput{Owner: user, Slot: "files", Filename: "clip.mov", Body: strings.NewReader(ftyp("qt  "))}); !errors.Is(e, media.ErrInvalid) {
		t.Fatal(e)
	}
}

func TestRegisteredFileTypes(t *testing.T) {
	word := media.FileType{MIME: "application/msword", Extensions: []string{"doc", "dot"},
		Match: func(b []byte) bool { return bytes.HasPrefix(b, []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")) }}
	data := media.FileType{MIME: "application/json", Extensions: []string{"json"},
		Match: func(b []byte) bool { return len(b) > 0 && (b[0] == '{' || b[0] == '[' || b[0] == '<') }}
	scan := media.FileType{MIME: "image/tiff", Extensions: []string{"tif", "tiff"},
		Match: func(b []byte) bool { return bytes.HasPrefix(b, []byte("II*\x00")) }}
	s := fileService(t, []media.FileType{word, data, scan}, "application/msword", "application/json", "image/tiff", "text/plain")
	upload := func(name, body string) (media.Asset, error) {
		return s.Upload(ctx, actor, media.UploadInput{Owner: user, Slot: "files", Filename: name, Body: strings.NewReader(body)})
	}
	a, e := upload("old.dot", "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")
	if e != nil || a.MIME != word.MIME || !strings.HasSuffix(a.Key, ".doc") {
		t.Fatal(a.MIME, a.Key, e)
	}
	if a, e = upload("page.tiff", "II*\x00\x08\x00\x00\x00"); e != nil || a.MIME != scan.MIME || !strings.HasSuffix(a.Key, ".tif") {
		t.Fatal(a.MIME, a.Key, e)
	}
	if a, e = upload("rows.json", `{"a":1}`); e != nil || a.MIME != data.MIME {
		t.Fatal(a.MIME, e)
	}
	renamed := "final.json"
	if _, e = s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Filename: &renamed}); e != nil {
		t.Fatal(e)
	}
	// A pin keeps working with a registered type.
	u, e := s.Attach(ctx, actor, media.AttachInput{Owner: user, Slot: "files", AssetID: a.ID, PinRevision: true})
	if e != nil {
		t.Fatal(e)
	}
	d, e := s.For(user).Slot("files").Open(ctx, actor, u.ID, "")
	if e != nil || d.Filename != renamed {
		t.Fatal(d.Filename, e)
	}
	d.Body.Close()
	for name, body := range map[string]string{"fake.doc": "words", "page.json": "<!doctype html><script>", "unnamed": "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1"} {
		if _, e = upload(name, body); !errors.Is(e, media.ErrInvalid) {
			t.Fatal(name, e)
		}
	}
	match := func([]byte) bool { return true }
	for name, bad := range map[string][]media.FileType{
		"no match":            {{MIME: "application/x-a", Extensions: []string{"a"}}},
		"no extension":        {{MIME: "application/x-a", Match: match}},
		"built-in type":       {{MIME: "image/png", Extensions: []string{"a"}, Match: match}},
		"built-in extension":  {{MIME: "application/x-a", Extensions: []string{"png"}, Match: match}},
		"active content":      {{MIME: "image/svg+xml", Extensions: []string{"svg"}, Match: match}},
		"html":                {{MIME: "text/html", Extensions: []string{"page"}, Match: match}},
		"parameters":          {{MIME: "text/x; charset=a", Extensions: []string{"a"}, Match: match}},
		"uppercase extension": {{MIME: "application/x-a", Extensions: []string{"A"}, Match: match}},
		"dotted extension":    {{MIME: "application/x-a", Extensions: []string{".a"}, Match: match}},
		"SVG by another name": {{MIME: "image/svg", Extensions: []string{"vector"}, Match: match}},
		"renamed SVG":         {{MIME: "image/svg+xml", Extensions: []string{"vector"}, Match: match}},
		"duplicate":           {word, word},
	} {
		c := media.Config{}
		_, _, _ = setup(t, nil, nil, func(v *media.Config) { c = *v })
		c.Types = bad
		if c.Validate() == nil {
			t.Fatal("accepted", name)
		}
	}
}

// A stored type can depend on the extension it was uploaded with. Renaming
// the file without one must not make it impossible to move.
func TestRenamedFilesKeepTheirType(t *testing.T) {
	s, _, _ := setup(t, nil, nil, func(c *media.Config) {
		slot := media.Slot{Name: "documents", Disk: "private", Visibility: media.Private, MaxBytes: 1 << 20, MIMEs: []string{"text/csv", "text/x-notes"}}
		c.Slots = map[string][]media.Slot{"user": {slot}}
		c.Types = []media.FileType{{MIME: "text/x-notes", Extensions: []string{"notes"}, Match: func(b []byte) bool { return strings.HasPrefix(string(b), "notes") }}}
	})
	for file, body := range map[string]string{"a.csv": "a,b\n1,2\n", "a.notes": "notes: one"} {
		u, e := s.For(user).Slot("documents").Upload(ctx, actor, file, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		a := u.Asset
		name := "report"
		if _, e = s.UpdateMetadata(ctx, actor, a.ID, media.MetadataPatch{Filename: &name}); e != nil {
			t.Fatal(e)
		}
		c, e := s.Copy(ctx, actor, media.DownloadRequest{Owner: user, Slot: "documents", AttachmentID: u.Attachment.ID}, media.UploadInput{Owner: other, Slot: "documents"}, nil)
		if e != nil || c.Asset.MIME != a.MIME {
			t.Fatal(file, c.Asset.MIME, e)
		}
		if e = s.For(user).Slot("documents").Detach(ctx, actor, u.Attachment.ID); e != nil {
			t.Fatal(e)
		}
		moved, e := s.Relocate(ctx, actor, media.RelocateInput{AssetID: a.ID, ExpectedRevision: 1, Owner: other, Slot: "documents"})
		if e != nil || moved.MIME != a.MIME {
			t.Fatal(file, moved.MIME, e)
		}
	}
}

func TestPhonePhotos(t *testing.T) {
	s := fileService(t, nil, "image/heic", "image/avif")
	for name, c := range map[string]struct{ file, body, want string }{
		"iphone":          {"IMG_1.HEIC", brands("heic", "mif1", "heic"), "image/heic"},
		"ten bit":         {"a.heic", brands("heix", "mif1"), "image/heic"},
		"generic":         {"a.heif", brands("mif1", "mif1", "heic"), "image/heic"},
		"generic avif":    {"a.avif", brands("mif1", "mif1", "avif"), "image/avif"},
		"no name":         {"photo", brands("heic", "mif1"), "image/heic"},
		"generic unknown": {"a.heic", brands("mif1", "mif1", "jpeg"), ""},
		"brand in data":   {"a.heic", brands("mif1", "mif1") + "heic", ""},
		"sequence":        {"a.heic", brands("hevc", "msf1", "hevc"), ""},
		"wrong name":      {"a.jpg", brands("heic", "mif1"), ""},
	} {
		a, e := s.Upload(ctx, actor, media.UploadInput{Owner: user, Slot: "files", Filename: c.file, Body: strings.NewReader(c.body + strings.Repeat("\x00", 32))})
		if a.MIME != c.want || c.want == "" && !errors.Is(e, media.ErrInvalid) || c.want != "" && e != nil {
			t.Error(name, a.MIME, e)
		}
	}
}
