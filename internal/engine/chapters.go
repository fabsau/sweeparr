package engine

import (
	"context"
	"encoding/binary"
	"io"
	"math/bits"
	"os"
	"slices"
	"strings"

	"github.com/fabsau/sweeparr/internal/db"
)

// Matroska stores Chapters as a direct child of Segment. Skip the payloads
// (including video clusters) by offset. Unknown lengths, malformed boundaries
// and multiple segments are inconclusive, never evidence of missing chapters.
func chapterlessMatroska(ctx context.Context, r io.ReaderAt, size int64) bool {
	var buf [12]byte
	read := func(offset int64) (id uint64, body, end int64, ok bool) {
		if offset < 0 || offset >= size {
			return
		}
		n, err := r.ReadAt(buf[:], offset)
		if err != nil && err != io.EOF || n < 2 {
			return
		}
		width := bits.LeadingZeros8(buf[0]) + 1
		if width > 4 || width >= n {
			return
		}
		for _, b := range buf[:width] {
			id = id<<8 | uint64(b)
		}
		length := bits.LeadingZeros8(buf[width]) + 1
		if length > 8 || width+length > n {
			return
		}
		payload := int64(buf[width] & (0xff >> length))
		for _, b := range buf[width+1 : width+length] {
			payload = payload<<8 | int64(b)
		}
		body = offset + int64(width+length)
		if payload == (1<<(7*length))-1 || payload > size-body {
			return
		}
		return id, body, body + payload, true
	}
	id, _, pos, ok := read(0)
	if !ok || id != 0x1a45dfa3 {
		return false
	}
	id, pos, end, ok := read(pos)
	if !ok || id != 0x18538067 || end != size {
		return false
	}
	tracks, cluster, info := false, false, false
	for count := 0; pos < end; count++ {
		if count >= 65536 || ctx.Err() != nil {
			return false
		}
		id, body, next, ok := read(pos)
		if !ok || next > end {
			return false
		}
		switch id {
		case 0x1043a770:
			return false // Chapters
		case 0x1654ae6b:
			tracks = next > body
		case 0x1f43b675:
			cluster = next > body
		case 0x1549a966:
			info = next > body
		case 0x114d9b74, 0x1c53bb6b, 0x1941a469, 0x1254c367, 0xec, 0xbf:
		default:
			return false
		}
		pos = next
	}
	return info && tracks && cluster
}

// chapterlessMP4 performs a bounded structural inspection of an ISO BMFF /
// QuickTime container (MP4/M4V/MOV) using ReadAt offsets without reading mdat
// media payloads. Returns true only when the top-level box structure and moov
// metadata are complete, well-formed, uncompressed, non-fragmented, and
// contain neither a Nero chapter list (moov/udta/chpl or trak/udta/chpl) nor
// a QuickTime chapter track reference (moov/trak/tref/chap).
func chapterlessMP4(ctx context.Context, r io.ReaderAt, size int64) bool {
	if size < 16 {
		return false
	}
	const maxBoxes = 4096
	boxesSeen := 0
	var hdr [16]byte
	readBox := func(offset, parentEnd int64) (boxType string, body, end int64, ok bool) {
		if ctx.Err() != nil || boxesSeen >= maxBoxes || offset < 0 || offset+8 > parentEnd {
			return "", 0, 0, false
		}
		boxesSeen++
		n, err := r.ReadAt(hdr[:8], offset)
		if (err != nil && err != io.EOF) || n < 8 {
			return "", 0, 0, false
		}
		sz32 := binary.BigEndian.Uint32(hdr[0:4])
		boxType = string(hdr[4:8])
		var boxSize int64
		var hdrLen int64 = 8
		switch sz32 {
		case 0:
			boxSize = parentEnd - offset
		case 1:
			if offset+16 > parentEnd {
				return "", 0, 0, false
			}
			n2, err2 := r.ReadAt(hdr[8:16], offset+8)
			if (err2 != nil && err2 != io.EOF) || n2 < 8 {
				return "", 0, 0, false
			}
			sz64 := binary.BigEndian.Uint64(hdr[8:16])
			rem := parentEnd - offset
			if rem < 16 || sz64 < 16 || sz64 > uint64(rem) {
				return "", 0, 0, false
			}
			boxSize = int64(sz64) //nolint:gosec // bounded above by positive int64 rem
			hdrLen = 16
		default:
			if int64(sz32) < 8 || int64(sz32) > parentEnd-offset {
				return "", 0, 0, false
			}
			boxSize = int64(sz32)
		}
		return boxType, offset + hdrLen, offset + boxSize, true
	}

	// Walk top-level boxes; skip mdat payloads by offset and track mdat ranges.
	type byteRange struct{ start, end int64 }
	var mdatRanges []byteRange
	hasFtyp, hasMdat := false, false
	moovCount := 0
	var moovBody, moovEnd int64
	for pos := int64(0); pos < size; {
		bt, body, next, ok := readBox(pos, size)
		if !ok || next <= pos || next > size {
			return false
		}
		switch bt {
		case "ftyp":
			if pos != 0 || next-body < 8 {
				return false
			}
			hasFtyp = true
		case "moov":
			if next <= body {
				return false
			}
			moovCount++
			moovBody, moovEnd = body, next
		case "mdat":
			if next > body {
				hasMdat = true
				mdatRanges = append(mdatRanges, byteRange{start: body, end: next})
			}
		case "free", "skip", "wide", "uuid", "meta", "pdin":
		default:
			// Fragmented (moof/mfra) or unrecognized top-level boxes are inconclusive.
			return false
		}
		pos = next
	}
	if !hasFtyp || !hasMdat || moovCount != 1 {
		return false
	}
	inMdat := func(off int64) bool {
		for _, mr := range mdatRanges {
			if off >= mr.start && off < mr.end {
				return true
			}
		}
		return false
	}

	// Inspect moov children for mvhd, trak, udta/chpl, trak/tref/chap, and disallow cmov/mvex.
	checkUdta := func(uBody, uEnd int64) bool {
		for p := uBody; p < uEnd; {
			bt, _, next, ok := readBox(p, uEnd)
			if !ok || next <= p || next > uEnd {
				// Some QuickTime udta boxes end with a 4-byte zero terminator.
				if uEnd-p == 4 {
					var z [4]byte
					if n, err := r.ReadAt(z[:], p); (err == nil || err == io.EOF) && n == 4 && z == [4]byte{} {
						return true
					}
				}
				return false
			}
			if bt == "chpl" {
				return false // Nero chapter list present
			}
			p = next
		}
		return true
	}
	checkTref := func(tBody, tEnd int64) bool {
		for p := tBody; p < tEnd; {
			bt, _, next, ok := readBox(p, tEnd)
			if !ok || next <= p || next > tEnd {
				return false
			}
			if bt == "chap" {
				return false // QuickTime chapter track reference present
			}
			p = next
		}
		return true
	}

	readFullBoxHeader := func(body, end int64) (version byte, ok bool) {
		if end-body < 4 {
			return 0, false
		}
		var b [4]byte
		n, err := r.ReadAt(b[:], body)
		if (err != nil && err != io.EOF) || n < 4 {
			return 0, false
		}
		return b[0], true
	}
	readU32At := func(off, end int64) (uint32, bool) {
		if off < 0 || off+4 > end {
			return 0, false
		}
		var b [4]byte
		n, err := r.ReadAt(b[:], off)
		if (err != nil && err != io.EOF) || n < 4 {
			return 0, false
		}
		return binary.BigEndian.Uint32(b[:]), true
	}
	validMvhd := func(body, end int64) bool {
		ver, ok := readFullBoxHeader(body, end)
		if !ok {
			return false
		}
		var minLen, tsOff int64
		switch ver {
		case 0:
			minLen, tsOff = 100, body+12
		case 1:
			minLen, tsOff = 112, body+20
		default:
			return false
		}
		if end-body < minLen {
			return false
		}
		ts, ok := readU32At(tsOff, end)
		return ok && ts > 0
	}
	validTkhd := func(body, end int64) bool {
		ver, ok := readFullBoxHeader(body, end)
		if !ok {
			return false
		}
		var minLen, idOff int64
		switch ver {
		case 0:
			minLen, idOff = 84, body+12
		case 1:
			minLen, idOff = 96, body+20
		default:
			return false
		}
		if end-body < minLen {
			return false
		}
		tid, ok := readU32At(idOff, end)
		return ok && tid > 0
	}
	validMdhd := func(body, end int64) bool {
		ver, ok := readFullBoxHeader(body, end)
		if !ok {
			return false
		}
		var minLen, tsOff int64
		switch ver {
		case 0:
			minLen, tsOff = 24, body+12
		case 1:
			minLen, tsOff = 36, body+20
		default:
			return false
		}
		if end-body < minLen {
			return false
		}
		ts, ok := readU32At(tsOff, end)
		return ok && ts > 0
	}
	validHdlr := func(body, end int64) bool {
		ver, ok := readFullBoxHeader(body, end)
		if !ok || ver != 0 || end-body < 24 {
			return false
		}
		var ht [4]byte
		n, err := r.ReadAt(ht[:], body+8)
		if (err != nil && err != io.EOF) || n < 4 {
			return false
		}
		for _, c := range ht {
			if c < 0x20 || c > 0x7e {
				return false
			}
		}
		return true
	}
	readU64At := func(off, end int64) (uint64, bool) {
		if off < 0 || off+8 > end {
			return 0, false
		}
		var b [8]byte
		n, err := r.ReadAt(b[:], off)
		if (err != nil && err != io.EOF) || n < 8 {
			return 0, false
		}
		return binary.BigEndian.Uint64(b[:]), true
	}
	validStsd := func(body, end int64) bool {
		ver, ok := readFullBoxHeader(body, end)
		if !ok || ver != 0 || end-body < 16 {
			return false
		}
		entryCount, ok := readU32At(body+4, end)
		if !ok || entryCount == 0 || entryCount > 1024 {
			return false
		}
		p := body + 8
		for i := uint32(0); i < entryCount; i++ {
			_, _, next, ok := readBox(p, end)
			if !ok || next <= p || next > end {
				return false
			}
			p = next
		}
		return p <= end
	}
	validStbl := func(body, end int64) bool {
		hasStsd, hasStts, hasStsc, hasStsz, hasStco := false, false, false, false, false
		for p := body; p < end; {
			bt, b, next, ok := readBox(p, end)
			if !ok || next <= p || next > end {
				return false
			}
			bodyLen := next - b
			switch bt {
			case "stsd":
				if !validStsd(b, next) {
					return false
				}
				hasStsd = true
			case "stts":
				if _, ok := readFullBoxHeader(b, next); !ok || bodyLen < 8 {
					return false
				}
				cnt, ok := readU32At(b+4, next)
				if !ok || cnt == 0 || bodyLen != 8+int64(cnt)*8 {
					return false
				}
				hasStts = true
			case "stsc":
				if _, ok := readFullBoxHeader(b, next); !ok || bodyLen < 8 {
					return false
				}
				cnt, ok := readU32At(b+4, next)
				if !ok || cnt == 0 || bodyLen != 8+int64(cnt)*12 {
					return false
				}
				hasStsc = true
			case "stsz":
				if _, ok := readFullBoxHeader(b, next); !ok || bodyLen < 12 {
					return false
				}
				sampleSize, ok1 := readU32At(b+4, next)
				sampleCount, ok2 := readU32At(b+8, next)
				if !ok1 || !ok2 || sampleCount == 0 {
					return false
				}
				if sampleSize == 0 {
					if bodyLen != 12+int64(sampleCount)*4 {
						return false
					}
				} else if bodyLen != 12 || int64(sampleSize) > size {
					return false
				}
				hasStsz = true
			case "stz2":
				if _, ok := readFullBoxHeader(b, next); !ok || bodyLen < 12 {
					return false
				}
				reserved, ok1 := readU32At(b+4, next)
				sampleCount, ok2 := readU32At(b+8, next)
				if !ok1 || !ok2 || sampleCount == 0 {
					return false
				}
				fieldSize := reserved & 0xff
				if reserved&0xffffff00 != 0 || (fieldSize != 4 && fieldSize != 8 && fieldSize != 16) {
					return false
				}
				entryBytes := (int64(sampleCount)*int64(fieldSize) + 7) / 8
				if bodyLen != 12+entryBytes {
					return false
				}
				hasStsz = true
			case "stco":
				if _, ok := readFullBoxHeader(b, next); !ok || bodyLen < 8 {
					return false
				}
				cnt, ok := readU32At(b+4, next)
				if !ok || cnt == 0 || bodyLen != 8+int64(cnt)*4 {
					return false
				}
				// Bounded check of chunk offsets: verify first/last (up to 64 samples) lie in mdat.
				step := uint32(1)
				if cnt > 64 {
					step = cnt / 64
				}
				for i := uint32(0); i < cnt; i += step {
					co, ok := readU32At(b+8+int64(i)*4, next)
					if !ok || !inMdat(int64(co)) {
						return false
					}
				}
				if cnt > 0 {
					co, ok := readU32At(b+8+int64(cnt-1)*4, next)
					if !ok || !inMdat(int64(co)) {
						return false
					}
				}
				hasStco = true
			case "co64":
				if _, ok := readFullBoxHeader(b, next); !ok || bodyLen < 8 {
					return false
				}
				cnt, ok := readU32At(b+4, next)
				if !ok || cnt == 0 || bodyLen != 8+int64(cnt)*8 {
					return false
				}
				step := uint32(1)
				if cnt > 64 {
					step = cnt / 64
				}
				for i := uint32(0); i < cnt; i += step {
					co, ok := readU64At(b+8+int64(i)*8, next)
					if !ok || size < 0 || co > uint64(size) || !inMdat(int64(co)) { //nolint:gosec // co bounded by non-negative int64 size
						return false
					}
				}
				if cnt > 0 {
					co, ok := readU64At(b+8+int64(cnt-1)*8, next)
					if !ok || size < 0 || co > uint64(size) || !inMdat(int64(co)) { //nolint:gosec // co bounded by non-negative int64 size
						return false
					}
				}
				hasStco = true
			}
			p = next
		}
		return hasStsd && hasStts && hasStsc && hasStsz && hasStco
	}
	validMinf := func(body, end int64) bool {
		hasStbl := false
		for p := body; p < end; {
			bt, b, next, ok := readBox(p, end)
			if !ok || next <= p || next > end {
				return false
			}
			if bt == "stbl" {
				if !validStbl(b, next) {
					return false
				}
				hasStbl = true
			}
			p = next
		}
		return hasStbl
	}
	validMdia := func(body, end int64) bool {
		hasMdhd, hasHdlr, hasMinf := false, false, false
		for p := body; p < end; {
			bt, b, next, ok := readBox(p, end)
			if !ok || next <= p || next > end {
				return false
			}
			switch bt {
			case "mdhd":
				if !validMdhd(b, next) {
					return false
				}
				hasMdhd = true
			case "hdlr":
				if !validHdlr(b, next) {
					return false
				}
				hasHdlr = true
			case "minf":
				if !validMinf(b, next) {
					return false
				}
				hasMinf = true
			}
			p = next
		}
		return hasMdhd && hasHdlr && hasMinf
	}

	hasMvhd := false
	validTraks := 0
	for pos := moovBody; pos < moovEnd; {
		bt, body, next, ok := readBox(pos, moovEnd)
		if !ok || next <= pos || next > moovEnd {
			return false
		}
		switch bt {
		case "mvhd":
			if !validMvhd(body, next) {
				return false
			}
			hasMvhd = true
		case "cmov", "mvex":
			// Compressed moov or fragmented mvex cannot prove absence of chapters.
			return false
		case "udta":
			if !checkUdta(body, next) {
				return false
			}
		case "trak":
			hasTkhd, hasMdia := false, false
			for tp := body; tp < next; {
				tbt, tbody, tnext, tok := readBox(tp, next)
				if !tok || tnext <= tp || tnext > next {
					return false
				}
				switch tbt {
				case "tkhd":
					if !validTkhd(tbody, tnext) {
						return false
					}
					hasTkhd = true
				case "mdia":
					if !validMdia(tbody, tnext) {
						return false
					}
					hasMdia = true
				case "tref":
					if !checkTref(tbody, tnext) {
						return false
					}
				case "udta":
					if !checkUdta(tbody, tnext) {
						return false
					}
				}
				tp = tnext
			}
			if !hasTkhd || !hasMdia {
				return false
			}
			validTraks++
		}
		pos = next
	}
	return hasMvhd && validTraks > 0
}

func excludeAbsentChapters(ctx context.Context, item *db.MediaItem, file *os.File) bool {
	if file == nil || item == nil || item.HasChapterBoundaries || len(item.FileParts) != 1 || !slices.Contains(item.Missing, "chapters") {
		return false
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != item.FileParts[0].Size {
		return false
	}
	lower := strings.ToLower(item.FileParts[0].Path)
	var absent bool
	switch {
	case strings.HasSuffix(lower, ".mkv"):
		absent = chapterlessMatroska(ctx, file, info.Size())
	case strings.HasSuffix(lower, ".mp4"), strings.HasSuffix(lower, ".m4v"), strings.HasSuffix(lower, ".mov"):
		absent = chapterlessMP4(ctx, file, info.Size())
	default:
		return false
	}
	if !absent {
		return false
	}
	item.Missing = slices.DeleteFunc(item.Missing, func(c string) bool { return c == "chapters" })
	if len(item.Missing) == 0 {
		item.Status = "complete"
	}
	return true
}
