package gost

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

// LogLine is one sanitized stdout/stderr line from the supervised GOST process.
type LogLine struct {
	Seq    uint64    `json:"seq"`
	Time   time.Time `json:"time"`
	Stream string    `json:"stream"` // stdout | stderr | system
	Line   string    `json:"line"`
}

// LogRing keeps the most recent GOST log lines in memory.
type LogRing struct {
	mu    sync.RWMutex
	cap   int
	items []LogLine
	seq   uint64
}

func NewLogRing(capacity int) *LogRing {
	if capacity <= 0 {
		capacity = 1000
	}
	return &LogRing{
		cap:   capacity,
		items: make([]LogLine, 0, capacity),
	}
}

func (r *LogRing) Append(stream, line string) {
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	entry := LogLine{
		Seq:    r.seq,
		Time:   time.Now().UTC(),
		Stream: stream,
		Line:   line,
	}
	if len(r.items) < r.cap {
		r.items = append(r.items, entry)
	} else {
		copy(r.items, r.items[1:])
		r.items[len(r.items)-1] = entry
	}
}

// Recent returns up to limit newest log lines in chronological order.
func (r *LogRing) Recent(limit int) []LogLine {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if limit <= 0 || limit > len(r.items) {
		limit = len(r.items)
	}
	start := len(r.items) - limit
	out := make([]LogLine, limit)
	copy(out, r.items[start:])
	return out
}

var (
	reBasicHeader = regexp.MustCompile(`(?i)((?:Proxy-)?Authorization:\s*Basic\s+)[A-Za-z0-9+/=]+`)
	rePasswordKV  = regexp.MustCompile(`(?i)("?password"?\s*[:=]\s*"?)([^"\s,}]+)`)
)

// SanitizeLogLine redacts known credential passwords and auth headers from logs.
func SanitizeLogLine(line string, secrets []string) string {
	out := reBasicHeader.ReplaceAllString(line, "${1}[REDACTED]")
	out = rePasswordKV.ReplaceAllString(out, "${1}[REDACTED]")
	for _, s := range secrets {
		if len(s) >= 4 {
			out = strings.ReplaceAll(out, s, "[REDACTED]")
		}
	}
	return out
}
