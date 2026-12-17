package nativeguest

import (
	"bytes"
	"testing"
)

func TestStreamOutput(t *testing.T) {
	var c capture
	source := bytes.Repeat([]byte{0, 255, 240, 159, 151, 180}, MaxExecutionStream/6+12)
	if n, err := c.Write(source); n != len(source) || err != nil {
		t.Fatal("must drain excess")
	}
	for start := 0; start < MaxExecutionStream; {
		p := c.page(Request{Offset: start, Limit: OutputChunk - 1}, true).Output
		if p == nil || !p.Truncated || p.End != (start+len(p.Data) == MaxExecutionStream) || !bytes.Equal(p.Data, source[start:start+len(p.Data)]) {
			t.Fatal("incorrect stream page")
		}
		start += len(p.Data)
	}
	if c.page(Request{Offset: MaxExecutionStream, Limit: 1}, false).Output.End || c.page(Request{Limit: OutputChunk + 1}, true).Error == "" {
		t.Fatal("invalid live boundary")
	}
}
