package transport

import (
	"io"
	"testing"
)

func TestTake(t *testing.T) {
	var b Body
	b.Reset([]byte("before"))
	if _, err := b.ReadByte(); err != nil {
		t.Fatal(err)
	}
	data := Take(&b)
	if string(data) != "efore" || cap(data) != len(data) || b.Len() != 0 || len(Take(&b)) != 0 {
		t.Fatal(data, b.Len())
	}
	if _, err := b.ReadByte(); err != io.EOF {
		t.Fatal(err)
	}
	if _, err := b.Seek(-2, io.SeekEnd); err != nil || string(Take(&b)) != "re" {
		t.Fatal(err)
	}
	if _, err := b.Seek(50, io.SeekStart); err != nil || len(Take(&b)) != 0 {
		t.Fatal(err)
	}
	b.Reset([]byte("after"))
	if string(Take(&b)) != "after" || b.Close() != nil {
		t.Fatal("reset did not replace the body")
	}
}
