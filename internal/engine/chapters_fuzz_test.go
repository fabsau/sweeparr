package engine

import (
	"bytes"
	"context"
	"testing"
)

func FuzzChapterlessMP4(f *testing.F) {
	f.Add([]byte("ftypisom\x00\x00\x02\x00isom"))
	f.Add([]byte("\x00\x00\x00\x08moov"))
	f.Add([]byte("\x00\x00\x00\x01moov\x00\x00\x00\x00\x00\x00\x00\x10"))
	f.Add([]byte{})
	f.Fuzz(func(_ *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		r := bytes.NewReader(data)
		_ = chapterlessMP4(context.Background(), r, int64(len(data)))
	})
}

func FuzzChapterlessMatroska(f *testing.F) {
	f.Add([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x80})
	f.Add([]byte{0x18, 0x53, 0x80, 0x67, 0xff})
	f.Add([]byte{})
	f.Fuzz(func(_ *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		r := bytes.NewReader(data)
		_ = chapterlessMatroska(context.Background(), r, int64(len(data)))
	})
}
