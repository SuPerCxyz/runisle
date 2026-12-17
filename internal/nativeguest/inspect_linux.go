package nativeguest

import (
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Inspect only this Guest's unprivileged job cgroup. Host PIDs, command
// arguments, environment, terminal buffers and /proc/*/cmdline are never sent.
func (a *agent) inspect(req Request) Response {
	a.mu.Lock()
	defer a.mu.Unlock()
	if req.Incarnation == "" || req.Incarnation != a.ready.Incarnation {
		return Response{Error: "SYNC_CONFLICT"}
	}
	if a.poisoned || a.shuttingDown || a.snapshotToken != "" {
		return Response{Error: "GUEST_BUSY"}
	}
	report := &Inspection{}
	switch req.Action {
	case "metrics":
		m, err := readGuestMetrics()
		if err != nil {
			return Response{Error: "GUEST_METRICS_UNAVAILABLE"}
		}
		report.Metrics = &m
	case "processes":
		report.Processes = []Process{}
		if !a.running {
			break
		}
		var tag string
		for id, exec := range a.executions {
			if exec.testService {
				continue
			}
			select {
			case <-exec.done:
				continue
			default:
				tag = id
			}
		}
		raw, err := os.ReadFile(groupPath + "/cgroup.procs")
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil || len(raw) > 8192 {
			return Response{Error: "GUEST_PROCESSES_UNAVAILABLE"}
		}
		for _, text := range strings.Fields(string(raw)) {
			pid, err := strconv.Atoi(text)
			if err != nil || pid <= 1 || pid > 2147483647 || strconv.Itoa(pid) != text {
				return Response{Error: "GUEST_PROCESSES_UNAVAILABLE"}
			}
			data, err := os.ReadFile("/proc/" + text + "/stat")
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			state := processState(string(data))
			if err != nil || state == "" {
				return Response{Error: "GUEST_PROCESSES_UNAVAILABLE"}
			}
			report.Processes = append(report.Processes, Process{PID: pid, State: state, ExecutionID: tag})
		}
		slices.SortFunc(report.Processes, func(a, b Process) int { return a.PID - b.PID })
		report.Processes = slices.Compact(report.Processes)
	default:
		return Response{Error: "INVALID_ARGUMENT"}
	}
	return Response{Inspection: report}
}

func processState(stat string) string {
	i := strings.LastIndex(stat, ") ")
	if i < 1 || i+3 >= len(stat) || stat[i+3] != ' ' {
		return ""
	}
	switch stat[i+2] {
	case 'R':
		return "running"
	case 'S':
		return "sleeping"
	case 'D':
		return "waiting"
	case 'T', 't':
		return "stopped"
	case 'X', 'x', 'Z':
		return "exited"
	case 'I':
		return "idle"
	default:
		return "unknown"
	}
}

func cpuTicks(raw string) (total, idle uint64, ok bool) {
	line, _, _ := strings.Cut(raw, "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return
	}
	// guest and guest_nice are already included in user and nice.
	for i, value := range fields[1:min(len(fields), 9)] {
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil || n > ^uint64(0)-total {
			return
		}
		total += n
		if i == 3 || i == 4 {
			idle += n
		}
	}
	return total, idle, true
}

func readGuestMetrics() (Metrics, error) {
	var m Metrics
	first, e1 := os.ReadFile("/proc/stat")
	time.Sleep(100 * time.Millisecond)
	second, e2 := os.ReadFile("/proc/stat")
	t1, i1, ok1 := cpuTicks(string(first))
	t2, i2, ok2 := cpuTicks(string(second))
	if e1 == nil && e2 == nil && ok1 && ok2 && t2 > t1 && i2 >= i1 && i2-i1 <= t2-t1 {
		percent := 100 * float64((t2-t1)-(i2-i1)) / float64(t2-t1)
		m.CPUPercent = &percent
	}
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return m, err
	}
	var disk unix.Statfs_t
	if err := unix.Statfs(Workspace, &disk); err != nil {
		return m, err
	}
	if info.Totalram < info.Freeram || info.Unit == 0 || disk.Bsize <= 0 || disk.Blocks < disk.Bfree {
		return m, errors.New("invalid Guest counters")
	}
	m.MemoryBytes = uint64(info.Totalram-info.Freeram) * uint64(info.Unit)
	m.DiskBytes = uint64(disk.Blocks-disk.Bfree) * uint64(disk.Bsize)
	m.ObservedAt = time.Now().UTC()
	return m, nil
}
