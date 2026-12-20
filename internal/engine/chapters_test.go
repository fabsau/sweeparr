package engine

import (
	"bytes"
	"testing"
)

func TestMatroskaAbsenceRequiresCompleteSegment(t *testing.T) {
	header := []byte{0x1a, 0x45, 0xdf, 0xa3, 0x80, 0x18, 0x53, 0x80, 0x67}
	data := []byte{0x15, 0x49, 0xa9, 0x66, 0x81, 1, 0x16, 0x54, 0xae, 0x6b, 0x81, 1, 0x1f, 0x43, 0xb6, 0x75, 0x81, 1}
	complete := append(append(bytes.Clone(header), byte(128+len(data))), data...)
	chapters := append(append(bytes.Clone(header), byte(128+len(data)+5)), data...)
	chapters = append(chapters, 0x10, 0x43, 0xa7, 0x70, 0x80)
	if !chapterlessMatroska(t.Context(), bytes.NewReader(complete), int64(len(complete))) {
		t.Fatal("valid chapterless segment rejected")
	}
	for i := range len(complete) {
		if chapterlessMatroska(t.Context(), bytes.NewReader(complete[:i]), int64(i)) {
			t.Fatal("truncated file", i)
		}
	}
	for _, b := range [][]byte{chapters, append(complete, 0), append(header, 0xff), {0, 0, 0, 0}} {
		if chapterlessMatroska(t.Context(), bytes.NewReader(b), int64(len(b))) {
			t.Fatal("ambiguous or chaptered file accepted")
		}
	}
}
