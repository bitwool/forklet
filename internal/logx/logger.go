package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bitwool/forklet/internal/model"
)

const (
	DefaultMaxBytes = 10 * 1024 * 1024 // 10 MB per log file
	DefaultMaxFiles = 5                // keep at most 5 rotated files
	defaultRingSize = 500
)

var (
	urlPattern    = regexp.MustCompile(`https?://[^\s"'<>]+`)
	secretPattern = regexp.MustCompile(`(?i)(bearer\s+|password[=:]\s*|secret[=:]\s*|token[=:]\s*|uuid[=:]\s*)([^\s,"';]+)`)
)

// Sanitize strips full URLs and common credential fragments before logging.
func Sanitize(s string) string {
	s = urlPattern.ReplaceAllStringFunc(s, func(raw string) string {
		return model.MaskURL(raw)
	})
	s = secretPattern.ReplaceAllString(s, "${1}[redacted]")
	return s
}

// Logger writes redacted structured logs to a size-rotated file and keeps an in-memory ring buffer.
type Logger struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	maxFiles int
	file     *os.File
	size     int64
	ring     []model.LogEntry
	ringCap  int
}

// New opens or creates a rotating redacted log file at path.
func New(path string, maxBytes int64, maxFiles int) (*Logger, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Logger{
		path:     path,
		maxBytes: maxBytes,
		maxFiles: maxFiles,
		file:     f,
		size:     info.Size(),
		ringCap:  defaultRingSize,
	}, nil
}

// Close closes the underlying log file.
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		err := l.file.Close()
		l.file = nil
		return err
	}
	return nil
}

// Log records a sanitized event to both the ring buffer and rotating file.
func (l *Logger) Log(level, subID string, port int, event, detail string) {
	entry := model.LogEntry{
		Time:   time.Now(),
		Level:  strings.ToUpper(level),
		SubID:  subID,
		Port:   port,
		Event:  Sanitize(event),
		Detail: Sanitize(detail),
	}

	line := formatEntry(entry)

	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.ring) >= l.ringCap {
		l.ring = append(l.ring[1:], entry)
	} else {
		l.ring = append(l.ring, entry)
	}

	if l.file == nil {
		return
	}
	if l.size+int64(len(line)) > l.maxBytes {
		_ = l.rotateLocked()
	}
	if n, err := l.file.WriteString(line); err == nil {
		l.size += int64(n)
	}
}

// Info logs an INFO event.
func (l *Logger) Info(subID string, port int, event, detail string) {
	l.Log("INFO", subID, port, event, detail)
}

// Warn logs a WARN event.
func (l *Logger) Warn(subID string, port int, event, detail string) {
	l.Log("WARN", subID, port, event, detail)
}

// Error logs an ERROR event.
func (l *Logger) Error(subID string, port int, event, detail string) {
	l.Log("ERROR", subID, port, event, detail)
}

// Entries returns a copy of recent log entries, newest first.
func (l *Logger) Entries() []model.LogEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]model.LogEntry, len(l.ring))
	for i := range l.ring {
		out[len(l.ring)-1-i] = l.ring[i]
	}
	return out
}

func (l *Logger) rotateLocked() error {
	if l.file != nil {
		_ = l.file.Close()
		l.file = nil
	}
	// Remove oldest if at limit, shift .N-1 -> .N
	oldest := fmt.Sprintf("%s.%d", l.path, l.maxFiles)
	_ = os.Remove(oldest)
	for i := l.maxFiles - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d", l.path, i)
		dst := fmt.Sprintf("%s.%d", l.path, i+1)
		_ = os.Rename(src, dst)
	}
	_ = os.Rename(l.path, fmt.Sprintf("%s.1", l.path))

	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	l.file = f
	l.size = 0
	return nil
}

func formatEntry(e model.LogEntry) string {
	var b strings.Builder
	b.WriteString(e.Time.Format("2006-01-02T15:04:05"))
	b.WriteString(" [")
	b.WriteString(e.Level)
	b.WriteString("]")
	if e.SubID != "" {
		b.WriteString(" sub=")
		b.WriteString(e.SubID)
	}
	if e.Port > 0 {
		fmt.Fprintf(&b, " port=%d", e.Port)
	}
	b.WriteString(" event=")
	b.WriteString(e.Event)
	if e.Detail != "" {
		b.WriteString(" detail=")
		b.WriteString(e.Detail)
	}
	b.WriteByte('\n')
	return b.String()
}
