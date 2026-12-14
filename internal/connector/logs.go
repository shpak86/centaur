package connector

import (
	"strings"
	"sync"
)

// logCapacity is how many log lines the console keeps in memory and serves to
// the web UI. It is deliberately small: the panel is for watching recent
// output, not for history — journald or `docker logs` have the full log.
const logCapacity = 300

// maxPartialLine bounds the memory taken by a line that is never terminated by
// '\n': without it such a writer would grow the buffer without limit. A JSON
// log record is far shorter than this.
const maxPartialLine = 64 << 10

// LogLine is one line of connector output, as served by GET /api/logs. Seq
// numbers grow by one per line and let the console ask for "everything after
// the last line I already have".
type LogLine struct {
	Seq  uint64 `json:"seq"`
	Line string `json:"line"`
}

// LogBuffer collects the connector's log output in a fixed-size ring, so the
// web console can show recent lines without reading journald or the container
// log. It is an io.Writer meant to be attached as a second sink next to
// stdout, and it is safe for concurrent use: slog records arrive from many
// goroutines.
type LogBuffer struct {
	mu      sync.Mutex
	lines   []LogLine // complete lines, oldest first; at most logCapacity
	last    uint64    // sequence number of the most recent line
	partial string    // a line not yet terminated by '\n'
}

// newLogBuffer creates a LogBuffer for the console. The capacity is fixed
// (logCapacity), so the memory held for logs is predictable.
func newLogBuffer() *LogBuffer {
	return &LogBuffer{lines: make([]LogLine, 0, logCapacity)}
}

// Write splits the incoming bytes into lines and stores the complete ones. A
// trailing fragment is joined with the next Write, so a record split over
// several calls stays one line.
func (b *LogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	pending := b.partial + string(p)
	b.partial = ""
	for {
		index := strings.IndexByte(pending, '\n')
		if index < 0 {
			break
		}
		b.append(pending[:index])
		pending = pending[index+1:]
	}
	// A writer that never sends '\n' must not grow the buffer without bound:
	// above the limit the fragment becomes a line of its own.
	if len(pending) > maxPartialLine {
		b.append(pending)
		pending = ""
	}
	b.partial = pending

	return len(p), nil
}

// Lines returns the stored lines whose sequence number is greater than after,
// oldest first. after = 0 returns everything the buffer holds.
func (b *LogBuffer) Lines(after uint64) []LogLine {
	b.mu.Lock()
	defer b.mu.Unlock()

	lines := make([]LogLine, 0, len(b.lines))
	for _, line := range b.lines {
		if line.Seq > after {
			lines = append(lines, line)
		}
	}
	return lines
}

// LastSeq returns the sequence number of the most recent line, or 0 when
// nothing has been stored. The console passes it back as ?since= to fetch only
// the lines written after it.
func (b *LogBuffer) LastSeq() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.last
}

// append stores one line, dropping the oldest one once the buffer is full. It
// must be called with the mutex held.
func (b *LogBuffer) append(line string) {
	b.last++
	if len(b.lines) == cap(b.lines) {
		copy(b.lines, b.lines[1:])
		b.lines = b.lines[:len(b.lines)-1]
	}
	b.lines = append(b.lines, LogLine{Seq: b.last, Line: line})
}
