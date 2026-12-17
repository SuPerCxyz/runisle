package guestpty

import "time"

const (
	MaxSize     = 1000
	MaxInput    = 64 << 10
	MaxOutput   = 256 << 10
	MaxSequence = 1<<31 - 1
	Open        = "open"
	Read        = "read"
	Write       = "write"
	Resize      = "resize"
	Close       = "close"
	Running     = "running"
	Exited      = "exited"
	Closed      = "closed"
	Expired     = "expired"
	Lost        = "lost"
)

type Request struct {
	Action      string
	ID          string
	Incarnation string
	Deadline    time.Time
	Executable  string            `json:",omitempty"`
	Args        []string          `json:",omitempty"`
	Directory   string            `json:",omitempty"`
	Env         map[string]string `json:",omitempty"`
	Rows        int               `json:",omitempty"`
	Cols        int               `json:",omitempty"`
	Cursor      int64             `json:",omitempty"`
	Sequence    int64             `json:",omitempty"`
	Nonce       string            `json:",omitempty"`
	Input       []byte            `json:",omitempty"`
}

type State struct {
	ID                string
	State             string
	Rows              int
	Cols              int
	Output            []byte
	Cursor            int64
	Truncated         bool
	NextInputSequence int64
	EOF               bool
}

func ValidSize(rows, cols int) bool {
	return rows >= 1 && rows <= MaxSize && cols >= 1 && cols <= MaxSize
}
