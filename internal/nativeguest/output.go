package nativeguest

import (
	"bytes"
	"io"
	"sync"
)

const MaxExecutionStream = 8 << 20
const OutputChunk = 256 << 10

type Output struct {
	Tag       string
	Stream    string
	Offset    int
	Data      []byte
	End       bool
	Truncated bool
}

type capture struct {
	mu        sync.Mutex
	data      bytes.Buffer
	truncated bool
}

func (s *capture) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := min(len(p), MaxExecutionStream-s.data.Len())
	s.data.Write(p[:keep])
	s.truncated = s.truncated || keep < len(p)
	return len(p), nil
}

func (s *capture) page(q Request, end bool) Response {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q.Offset < 0 || q.Offset > s.data.Len() || q.Limit <= 0 || q.Limit > OutputChunk {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	stop := min(q.Offset+q.Limit, s.data.Len())
	return Response{Output: &Output{Tag: q.Tag, Stream: q.Path, Offset: q.Offset, Data: bytes.Clone(s.data.Bytes()[q.Offset:stop]), End: end && stop == s.data.Len(), Truncated: s.truncated}}
}

func captureWriter(first io.Writer, s *capture) io.Writer {
	if s == nil {
		return first
	}
	return io.MultiWriter(first, s)
}
