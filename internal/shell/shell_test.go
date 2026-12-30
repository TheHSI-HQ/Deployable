package shell

import (
	"io"
	"os"
	"testing"
)

func TestPrefixWriterStreamsPartialLines(t *testing.T) {
	r, wp, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = wp
	w := &PrefixWriter{prefix: "> "}
	w.Write([]byte("Name: "))  // a prompt, no newline yet
	w.Write([]byte("a\nb\nc")) // finishes the line, then a partial one
	w.Flush()
	wp.Close()
	os.Stdout = old
	got, _ := io.ReadAll(r)
	if want := "> Name: a\n> b\n> c\n"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
