package plugins

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/ulikunitz/xz/lzma"
)

// 7z header property IDs.
const (
	szEnd = iota
	szHeader
	szArchiveProperties
	szAdditionalStreams
	szMainStreams
	szFilesInfo
	szPackInfo
	szUnpackInfo
	szSubStreams
	szSize
	szCRC
	szFolder
	szUnpackSize
	szNumUnpackStream
	szEmptyStream
	szEmptyFile
	szAnti
	szName
	szCTime
	szATime
	szMTime
	szAttributes
	szComment
	szEncodedHeader
	szStartPos
	szDummy
)

const (
	szSignatureLen  = 32
	szMaxHeader     = 4 << 20
	szMaxCoders     = 8
	szMaxProperties = 64
)

var errSevenZipHeader = errors.New("invalid 7z: unsupported or corrupt header")

// checkSevenZipHeader walks the header as github.com/bodgit/sevenzip does,
// before that library sees it. The library allocates slices from declared
// counts and decoder windows from coder properties; a few hundred bytes can ask
// for gigabytes, which kills the process and cannot be recovered. It also
// detects encryption, which the library does not report.
func checkSevenZipHeader(data []byte, maxEntries int) error {
	if len(data) < szSignatureLen {
		return errSevenZipHeader
	}
	offset := binary.LittleEndian.Uint64(data[12:])
	size := binary.LittleEndian.Uint64(data[20:])
	body := uint64(len(data) - szSignatureLen)
	if offset > body || size > body-offset || size > szMaxHeader {
		return errSevenZipHeader
	}
	s := &szScanner{r: bytes.NewReader(data[szSignatureLen+offset:][:size]), maxEntries: uint64(maxEntries)}
	id := s.byte()
	if id == szEncodedHeader {
		info := s.streamsInfo()
		if s.err != nil {
			return s.err
		}
		header, err := info.decodeHeader(data[szSignatureLen:])
		if err != nil {
			return err
		}
		s.r = bytes.NewReader(header)
		id = s.byte()
	}
	if id != szHeader {
		s.fail(errSevenZipHeader)
	}
	s.header()
	return s.err
}

// szScanner reads header fields and keeps the first error. After an error it
// returns zeros, so callers only check err where they allocate or loop.
type szScanner struct {
	r          *bytes.Reader
	maxEntries uint64
	err        error
}

type szCoder struct {
	id, properties []byte
}

type szStreams struct {
	position    uint64
	packSizes   []uint64
	folders     [][]szCoder
	unpackSizes [][]uint64
}

func (s *szScanner) fail(err error) {
	if s.err == nil {
		s.err = err
	}
}

func (s *szScanner) byte() byte {
	if s.err != nil {
		return 0
	}
	b, err := s.r.ReadByte()
	if err != nil {
		s.fail(errSevenZipHeader)
	}
	return b
}

func (s *szScanner) expect(id byte) {
	if s.byte() != id {
		s.fail(errSevenZipHeader)
	}
}

func (s *szScanner) bytes(n uint64) []byte {
	if s.err != nil || n > uint64(s.r.Len()) {
		s.fail(errSevenZipHeader)
		return nil
	}
	b := make([]byte, n)
	_, _ = io.ReadFull(s.r, b)
	return b
}

// number reads 7z's variable-length unsigned integer.
func (s *szScanner) number() uint64 {
	first := s.byte()
	var v uint64
	mask := byte(0x80)
	for i := range 8 {
		if first&mask == 0 {
			return v | uint64(first&(mask-1))<<(8*i)
		}
		v |= uint64(s.byte()) << (8 * i)
		mask >>= 1
	}
	return v
}

// count reads a number that sizes an allocation or a loop.
func (s *szScanner) count(limit uint64, tooMany error) uint64 {
	n := s.number()
	if n > limit {
		s.fail(tooMany)
	}
	if s.err != nil {
		return 0
	}
	return n
}

func (s *szScanner) entryCount() uint64 {
	return s.count(s.maxEntries, tooManyEntries(int(s.maxEntries)))
}

// bits reads a bit vector of n flags and returns how many are set.
func (s *szScanner) bits(n uint64) (set []bool) {
	set = make([]bool, n)
	var b byte
	for i := range set {
		if i%8 == 0 {
			b = s.byte()
		}
		set[i] = b&(0x80>>(i%8)) != 0
	}
	return set
}

// defined reads an optional bit vector and returns how many of n are defined.
func (s *szScanner) defined(n uint64) (total uint64) {
	if s.byte() != 0 {
		return n
	}
	for _, set := range s.bits(n) {
		if set {
			total++
		}
	}
	return total
}

func (s *szScanner) digests(n uint64) { s.bytes(4 * s.defined(n)) }

func (s *szScanner) streamsInfo() szStreams {
	var info szStreams
	id := s.byte()
	if id == szPackInfo {
		info.position = s.number()
		// Every pack stream feeds a coder of one of at most maxEntries folders.
		n := s.count(4*s.maxEntries, errSevenZipHeader)
		id = s.byte()
		if id == szSize {
			for range n {
				info.packSizes = append(info.packSizes, s.number())
			}
			id = s.byte()
		}
		if id == szCRC {
			s.digests(n)
			id = s.byte()
		}
		if id != szEnd {
			s.fail(errSevenZipHeader)
		}
		id = s.byte()
	}
	if id == szUnpackInfo {
		s.unpackInfo(&info)
		id = s.byte()
	}
	if id == szSubStreams {
		s.subStreams(len(info.folders))
		id = s.byte()
	}
	if id != szEnd {
		s.fail(errSevenZipHeader)
	}
	return info
}

func (s *szScanner) unpackInfo(info *szStreams) {
	s.expect(szFolder)
	folders := s.entryCount()
	s.expect(0) // not external
	var outputs []uint64
	for range folders {
		coders, out := s.folder()
		if s.err != nil {
			return
		}
		info.folders = append(info.folders, coders)
		outputs = append(outputs, out)
	}
	s.expect(szUnpackSize)
	for _, out := range outputs {
		var sizes []uint64
		for range out {
			sizes = append(sizes, s.number())
		}
		info.unpackSizes = append(info.unpackSizes, sizes)
	}
	id := s.byte()
	if id == szCRC {
		s.digests(folders)
		id = s.byte()
	}
	if id != szEnd {
		s.fail(errSevenZipHeader)
	}
}

func (s *szScanner) folder() (coders []szCoder, outputs uint64) {
	n := s.count(szMaxCoders, errSevenZipHeader)
	var inputs uint64
	for range n {
		flags := s.byte()
		c := szCoder{id: s.bytes(uint64(flags & 0x0f))}
		in, out := uint64(1), uint64(1)
		if flags&0x10 != 0 {
			in, out = s.count(szMaxCoders, errSevenZipHeader), s.count(1, errSevenZipHeader)
		}
		if flags&0x20 != 0 {
			c.properties = s.bytes(s.count(szMaxProperties, errSevenZipHeader))
		}
		if s.err == nil {
			s.fail(checkSevenZipCoder(c))
		}
		inputs, outputs = inputs+in, outputs+out
		coders = append(coders, c)
	}
	if outputs == 0 || inputs < outputs {
		s.fail(errSevenZipHeader)
		return nil, 0
	}
	for range outputs - 1 {
		s.number()
		s.number()
	}
	if packed := inputs - (outputs - 1); packed > 1 {
		for range packed {
			s.number()
		}
	}
	return coders, outputs
}

func checkSevenZipCoder(c szCoder) error {
	var window uint64
	switch string(c.id) {
	case "\x06\xf1\x07\x01": // AES-256
		return errArchiveEncrypted
	case "\x03\x01\x01": // LZMA
		if len(c.properties) != 5 {
			return errSevenZipHeader
		}
		window = uint64(binary.LittleEndian.Uint32(c.properties[1:]))
	case "\x21": // LZMA2
		if len(c.properties) != 1 || c.properties[0] > 40 {
			return errSevenZipHeader
		}
		window = uint64(2|c.properties[0]&1) << (c.properties[0]/2 + 11)
	case "\x03\x04\x01": // PPMd
		if len(c.properties) != 5 {
			return errSevenZipHeader
		}
		window = uint64(binary.LittleEndian.Uint32(c.properties[1:]))
	}
	if window > maxArchiveDictionary {
		return fmt.Errorf("invalid 7z: decompression window exceeds %d bytes", maxArchiveDictionary)
	}
	return nil
}

func (s *szScanner) subStreams(folders int) {
	streams := make([]uint64, folders)
	for i := range streams {
		streams[i] = 1
	}
	id := s.byte()
	if id == szNumUnpackStream {
		for i := range streams {
			streams[i] = s.entryCount()
		}
		id = s.byte()
	}
	var files uint64
	for _, n := range streams {
		files += n // at most maxEntries folders of maxEntries streams
	}
	if files > s.maxEntries {
		s.fail(tooManyEntries(int(s.maxEntries)))
	}
	if s.err != nil {
		return
	}
	if id == szSize {
		for _, n := range streams {
			for j := uint64(1); j < n; j++ {
				s.number()
			}
		}
		id = s.byte()
	}
	if id == szCRC {
		s.digests(files)
		id = s.byte()
	}
	if id != szEnd {
		s.fail(errSevenZipHeader)
	}
}

// header walks the plain header that follows its ID.
func (s *szScanner) header() {
	id := s.byte()
	if id == szMainStreams {
		s.streamsInfo()
		id = s.byte()
	}
	if id == szFilesInfo {
		s.filesInfo()
		id = s.byte()
	}
	if id != szEnd {
		s.fail(errSevenZipHeader)
	}
}

func (s *szScanner) filesInfo() {
	files := s.entryCount()
	var emptyStreams uint64
	for s.err == nil {
		property := s.byte()
		if property == szEnd {
			return
		}
		length := s.number()
		switch property {
		case szEmptyStream:
			for _, empty := range s.bits(files) {
				if empty {
					emptyStreams++
				}
			}
		case szEmptyFile:
			s.bits(emptyStreams)
		case szCTime, szATime, szMTime:
			n := s.defined(files)
			s.expect(0) // not external
			s.bytes(8 * n)
		case szAttributes:
			n := s.defined(files)
			s.expect(0)
			s.bytes(4 * n)
		case szName:
			s.expect(0)
			s.bytes(length - 1) // length 0 wraps and fails
		case szDummy:
			s.bytes(length)
		default:
			s.fail(errSevenZipHeader)
		}
	}
}

// decodeHeader unpacks a compressed header. body is the archive after its
// signature header. 7-Zip writes such headers with one LZMA or LZMA2 coder.
func (info szStreams) decodeHeader(body []byte) ([]byte, error) {
	if len(info.folders) != 1 || len(info.folders[0]) != 1 || len(info.packSizes) != 1 {
		return nil, errSevenZipHeader
	}
	size, packed := info.unpackSizes[0][0], info.packSizes[0]
	if size > szMaxHeader || info.position > uint64(len(body)) || packed > uint64(len(body))-info.position {
		return nil, errSevenZipHeader
	}
	coder := info.folders[0][0]
	var r io.Reader = bytes.NewReader(body[info.position:][:packed])
	var err error
	switch string(coder.id) {
	case "\x00": // copy
	case "\x03\x01\x01":
		header := binary.LittleEndian.AppendUint64(bytes.Clone(coder.properties), size)
		r, err = lzma.NewReader(io.MultiReader(bytes.NewReader(header), r))
	case "\x21":
		p := coder.properties[0]
		r, err = lzma.Reader2Config{DictCap: int(2|p&1) << (p/2 + 11)}.NewReader2(r)
	default:
		return nil, errSevenZipHeader
	}
	if err != nil {
		return nil, errSevenZipHeader
	}
	header := make([]byte, size)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, errSevenZipHeader
	}
	return header, nil
}
