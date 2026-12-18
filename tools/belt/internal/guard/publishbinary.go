package guard

import (
	"archive/zip"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	_ "image/gif"  // image.DecodeConfig reads GIF headers
	_ "image/jpeg" // and JPEG ones
	_ "image/png"  // and PNG ones
	"io"
	"unicode/utf16"
)

// headerReadLimit bounds what knownBinary reads of one file: headers, load
// commands, a zip's central directory, a symbol table a parser reads with
// them, and the first block of a compressed stream. A file whose parser
// needs more is read as text, which the budget then stops.
const headerReadLimit = 16 << 20

// headSize is how much of a file's start knownBinary reads for the magic
// and the xz and zstd header checks.
const headSize = 32

// errPastHeader is the error a parser gets once it reads past
// headerReadLimit.
var errPastHeader = errors.New("read past the header limit")

// headerReader is an io.ReaderAt that fails a read past what is left of
// headerReadLimit, so no parser reads a large file through.
type headerReader struct {
	r    io.ReaderAt
	left int64
}

func (h *headerReader) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) > h.left {
		return 0, errPastHeader
	}
	n, err := h.r.ReadAt(p, off)
	h.left -= int64(n)
	return n, err
}

// binaryFormat pairs the bytes a format starts with and the check that its
// header parses, given the file, its size and its first headSize bytes.
type binaryFormat struct {
	magic  string
	parses func(r io.ReaderAt, size int64, head []byte) bool
}

// binaryFormats are the binary formats a release ships that belt passes
// unread, each by its magic and a parse of its header with the standard
// library: a gzip or bzip2 stream that gives its first byte, a zip archive
// whose central directory reads, an ELF, Mach-O (thin or fat) or PE
// executable, and a PNG, JPEG or GIF image. xz and zstd have no standard
// library reader, so their stream headers are checked by hand (xzStream,
// zstdStream). Any other file is scanned as its bytes (docs/adr/0015).
var binaryFormats = []binaryFormat{
	{"\x1f\x8b", gzipStream},
	{"BZh", bzip2Stream},
	{"\xfd7zXZ\x00", xzStream},
	{"\x28\xb5\x2f\xfd", zstdStream},
	{"PK\x03\x04", zipArchive},
	{"PK\x05\x06", zipArchive},
	{"\x7fELF", func(r io.ReaderAt, _ int64, _ []byte) bool { return parsed(elf.NewFile(r)) }},
	{"\xfe\xed\xfa\xce", machoFile},
	{"\xfe\xed\xfa\xcf", machoFile},
	{"\xce\xfa\xed\xfe", machoFile},
	{"\xcf\xfa\xed\xfe", machoFile},
	{
		"\xca\xfe\xba\xbe",
		func(r io.ReaderAt, _ int64, _ []byte) bool { return parsed(macho.NewFatFile(r)) },
	},
	{"MZ", func(r io.ReaderAt, _ int64, _ []byte) bool { return parsed(pe.NewFile(r)) }},
	{"\x89PNG\r\n\x1a\n", imageHeader},
	{"\xff\xd8\xff", imageHeader},
	{"GIF87a", imageHeader},
	{"GIF89a", imageHeader},
}

// binaryFormatNames names binaryFormats for a deny reason.
const binaryFormatNames = "gzip, bzip2, xz, zstd, zip, ELF, Mach-O, PE, PNG, JPEG, GIF"

// knownBinary reports whether the file r of size bytes is one of
// binaryFormats, read no further than its parser needs (headerReadLimit).
// A file whose header parses is skipped whole, whatever follows the header,
// text included. A file that only starts with a magic and does not parse is
// not.
func knownBinary(r io.ReaderAt, size int64) bool {
	h := &headerReader{r: r, left: headerReadLimit}
	head := make([]byte, min(size, headSize))
	n, _ := h.ReadAt(head, 0)
	head = head[:n]
	for _, f := range binaryFormats {
		if bytes.HasPrefix(head, []byte(f.magic)) {
			return f.parses(h, size, head)
		}
	}
	return false
}

// parsed reports whether a debug/* reader parsed its file's headers.
func parsed[F io.Closer](f F, err error) bool {
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// machoFile reports whether r holds a thin Mach-O file whose header and
// load commands parse.
func machoFile(r io.ReaderAt, _ int64, _ []byte) bool {
	return parsed(macho.NewFile(r))
}

// firstByte reports whether a compressed stream gives its first byte of
// output, or ends cleanly with none.
func firstByte(zr io.Reader) bool {
	_, err := io.ReadFull(zr, make([]byte, 1))
	return err == nil || err == io.EOF
}

// gzipStream reports whether r holds a gzip stream whose header reads and
// which gives its first byte.
func gzipStream(r io.ReaderAt, size int64, _ []byte) bool {
	zr, err := gzip.NewReader(io.NewSectionReader(r, 0, size))
	return err == nil && firstByte(zr)
}

// bzip2Stream reports whether r holds a bzip2 stream that gives its first
// byte.
func bzip2Stream(r io.ReaderAt, size int64, _ []byte) bool {
	return firstByte(bzip2.NewReader(io.NewSectionReader(r, 0, size)))
}

// zipArchive reports whether r holds a zip archive whose central directory
// reads. A name that leaves the archive's folder still parses.
func zipArchive(r io.ReaderAt, size int64, _ []byte) bool {
	_, err := zip.NewReader(r, size)
	return err == nil || errors.Is(err, zip.ErrInsecurePath)
}

// imageHeader reports whether r holds an image whose header decodes.
func imageHeader(r io.ReaderAt, size int64, _ []byte) bool {
	_, _, err := image.DecodeConfig(io.NewSectionReader(r, 0, size))
	return err == nil
}

// xzStream reports whether head starts an xz stream header: the magic,
// two flag bytes that set only a check type the format defines, and their
// CRC-32.
func xzStream(_ io.ReaderAt, _ int64, head []byte) bool {
	if len(head) < 12 {
		return false
	}
	flags := head[6:8]
	switch flags[1] {
	case 0x00, 0x01, 0x04, 0x0a:
	default:
		return false
	}
	return flags[0] == 0 && crc32.ChecksumIEEE(flags) == binary.LittleEndian.Uint32(head[8:])
}

// zstdStream reports whether head starts a zstd frame: the magic, a frame
// header descriptor with its reserved bit clear, and a first block header
// of a type the format defines (RFC 8878).
func zstdStream(_ io.ReaderAt, _ int64, head []byte) bool {
	if len(head) < 5 {
		return false
	}
	fhd := head[4]
	if fhd&0x08 != 0 {
		return false
	}
	single := fhd&0x20 != 0
	at := 5 + []int{0, 1, 2, 4}[fhd&0x03] // the dictionary id
	if !single {
		at++ // the window descriptor
	}
	fcs := []int{0, 2, 4, 8}[fhd>>6]
	if fcs == 0 && single {
		fcs = 1
	}
	at += fcs
	if at+3 > len(head) {
		return false
	}
	return head[at]>>1&0x03 != 3
}

// referencedText returns what belt scans of a file's bytes: the bytes as
// they are, and after them, for a file that starts with a UTF-16 byte
// order mark, the text decoded. The bytes stay in, so a mark in front of
// plain text hides nothing.
func referencedText(b []byte) string {
	var order binary.ByteOrder
	switch {
	case bytes.HasPrefix(b, []byte{0xff, 0xfe}):
		order = binary.LittleEndian
	case bytes.HasPrefix(b, []byte{0xfe, 0xff}):
		order = binary.BigEndian
	default:
		return string(b)
	}
	units := make([]uint16, (len(b)-2)/2)
	for i := range units {
		units[i] = order.Uint16(b[2+2*i:])
	}
	return string(b) + "\n" + string(utf16.Decode(units))
}
