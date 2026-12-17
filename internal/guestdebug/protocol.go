package guestdebug

import (
	"io/fs"
	"path"
	"strings"
	"time"
)

const (
	Delve   = "delve"
	Debugpy = "debugpy"

	MaxBreakpoints = 1000
	MaxSession     = 15 * time.Minute
	MaxFrames      = 32
	MaxVariables   = 80
)

type Breakpoint struct {
	Path string `json:"path"`
	Line int    `json:"line"`
}

type Start struct {
	Adapter     string       `json:"adapter"`
	Program     string       `json:"program"`
	WorkingDir  string       `json:"working_dir"`
	Args        []string     `json:"args,omitempty"`
	Breakpoints []Breakpoint `json:"breakpoints,omitempty"`
}

type Request struct {
	ID          string
	Incarnation string
	Action      string
	Nonce       string       `json:",omitempty"`
	Start       *Start       `json:",omitempty"`
	Deadline    time.Time    `json:",omitempty"`
	CPUMillis   int          `json:",omitempty"`
	IncludeVars bool         `json:",omitempty"`
	FrameID     *int         `json:",omitempty"`
	Breakpoints []Breakpoint `json:",omitempty"`
}

type Frame struct {
	ID   int    `json:"frame_id"`
	Name string `json:"name"`
	Path string `json:"path,omitempty"`
	Line int    `json:"line,omitempty"`
}

type Variable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Type  string `json:"type,omitempty"`
}

type View struct {
	State     string
	Event     string
	Frames    []Frame    `json:",omitempty"`
	Variables []Variable `json:",omitempty"`
	Truncated bool
}

func ValidPath(value string) bool {
	return len(value) <= 4096 && fs.ValidPath(value) && !strings.ContainsAny(value, "\x00\\")
}

func ValidBreakpoints(points []Breakpoint) bool {
	if len(points) > MaxBreakpoints {
		return false
	}
	size := 0
	for _, point := range points {
		size += len(point.Path)
		if !ValidPath(point.Path) || point.Path == "." || point.Line < 1 || point.Line > 2147483647 || size > 64<<10 {
			return false
		}
	}
	return true
}

func (s Start) Valid() bool {
	if s.Adapter != Delve && s.Adapter != Debugpy || !ValidPath(s.Program) || s.Program == "." ||
		s.Adapter == Debugpy && path.Ext(s.Program) != ".py" || !ValidPath(s.WorkingDir) ||
		len(s.Args) > 256 || !ValidBreakpoints(s.Breakpoints) {
		return false
	}
	total := 0
	for _, argument := range s.Args {
		total += len(argument)
		if len(argument) > 4096 || total > 64<<10 || strings.ContainsRune(argument, 0) {
			return false
		}
	}
	return true
}

func ValidAction(action string, points []Breakpoint) bool {
	switch action {
	case "set_breakpoints":
		return ValidBreakpoints(points)
	case "continue", "pause", "next", "step_in", "step_out":
		return len(points) == 0
	default:
		return false
	}
}
