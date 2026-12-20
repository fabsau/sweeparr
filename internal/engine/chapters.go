package engine

import (
	"context"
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

func excludeAbsentChapters(ctx context.Context, item *db.MediaItem, file *os.File) bool {
	if len(item.FileParts) != 1 || !slices.Contains(item.Missing, "chapters") || !strings.HasSuffix(strings.ToLower(item.FileParts[0].Path), ".mkv") {
		return false
	}
	if !chapterlessMatroska(ctx, file, item.FileParts[0].Size) {
		return false
	}
	item.Missing = slices.DeleteFunc(item.Missing, func(c string) bool { return c == "chapters" })
	if len(item.Missing) == 0 {
		item.Status = "complete"
	}
	return true
}
