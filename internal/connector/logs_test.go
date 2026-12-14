package connector

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// restoreDefaultLogger keeps a test that installs the process-wide JSON logger
// from leaking it into the tests that run after it.
func restoreDefaultLogger(t *testing.T) {
	t.Helper()

	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
}

func TestLogBufferStoresCompleteLines(t *testing.T) {
	buffer := newLogBuffer()

	// One Write may carry several lines and a record may be split over two
	// writes: both must end up as whole lines.
	if _, err := buffer.Write([]byte("first\nsecond\npar")); err != nil {
		t.Fatalf("Write() = %v, want nil", err)
	}
	if _, err := buffer.Write([]byte("tial\n")); err != nil {
		t.Fatalf("Write() = %v, want nil", err)
	}

	want := []string{"first", "second", "partial"}
	lines := buffer.Lines(0)
	if len(lines) != len(want) {
		t.Fatalf("Lines(0) = %v, want %d lines", lines, len(want))
	}
	for i, line := range lines {
		if line.Line != want[i] {
			t.Fatalf("line %d = %q, want %q", i, line.Line, want[i])
		}
		if line.Seq != uint64(i+1) {
			t.Fatalf("line %d seq = %d, want %d", i, line.Seq, i+1)
		}
	}
	if got := buffer.LastSeq(); got != uint64(len(want)) {
		t.Fatalf("LastSeq() = %d, want %d", got, len(want))
	}
}

func TestLogBufferDropsOldestLines(t *testing.T) {
	buffer := newLogBuffer()

	const extra = 5
	for i := 1; i <= logCapacity+extra; i++ {
		if _, err := buffer.Write([]byte(fmt.Sprintf("line %d\n", i))); err != nil {
			t.Fatalf("Write() = %v, want nil", err)
		}
	}

	lines := buffer.Lines(0)
	if len(lines) != logCapacity {
		t.Fatalf("Lines(0) returned %d lines, want the capacity %d", len(lines), logCapacity)
	}
	// The oldest lines are dropped, and the sequence numbers keep growing, so
	// a client that keeps polling never sees a number twice.
	if lines[0].Line != fmt.Sprintf("line %d", extra+1) {
		t.Fatalf("oldest stored line = %q, want %q", lines[0].Line, fmt.Sprintf("line %d", extra+1))
	}
	last := lines[len(lines)-1]
	if last.Line != fmt.Sprintf("line %d", logCapacity+extra) || last.Seq != logCapacity+extra {
		t.Fatalf("newest stored line = %+v, want line %d with seq %d", last, logCapacity+extra, logCapacity+extra)
	}
}

func TestLogBufferSince(t *testing.T) {
	buffer := newLogBuffer()

	// Nothing has been captured yet: there is no sequence number to poll with.
	if got := buffer.LastSeq(); got != 0 {
		t.Fatalf("LastSeq() = %d on an empty buffer, want 0", got)
	}

	for i := 1; i <= 3; i++ {
		if _, err := buffer.Write([]byte(fmt.Sprintf("line %d\n", i))); err != nil {
			t.Fatalf("Write() = %v, want nil", err)
		}
	}

	if lines := buffer.Lines(2); len(lines) != 1 || lines[0].Line != "line 3" {
		t.Fatalf("Lines(2) = %v, want only line 3", lines)
	}
	if lines := buffer.Lines(3); len(lines) != 0 {
		t.Fatalf("Lines(3) = %v, want nothing", lines)
	}
	// A caller that has never polled (or has been away) gets the whole buffer.
	if lines := buffer.Lines(0); len(lines) != 3 {
		t.Fatalf("Lines(0) returned %d lines, want 3", len(lines))
	}
}

func TestLogBufferBoundsUnterminatedLine(t *testing.T) {
	buffer := newLogBuffer()

	// A writer that never sends '\n' must not grow the buffer without bound.
	fragment := strings.Repeat("x", maxPartialLine+10)
	if _, err := buffer.Write([]byte(fragment)); err != nil {
		t.Fatalf("Write() = %v, want nil", err)
	}

	lines := buffer.Lines(0)
	if len(lines) != 1 {
		t.Fatalf("Lines(0) returned %d lines, want the flushed fragment", len(lines))
	}
	if len(lines[0].Line) != len(fragment) {
		t.Fatalf("stored fragment length = %d, want %d", len(lines[0].Line), len(fragment))
	}
}

func TestLogBufferIsConcurrencySafe(t *testing.T) {
	buffer := newLogBuffer()

	const writers, perWriter = 8, 50
	var wg sync.WaitGroup
	for writer := 0; writer < writers; writer++ {
		wg.Add(1)
		go func(writer int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				if _, err := buffer.Write([]byte(fmt.Sprintf("writer %d line %d\n", writer, i))); err != nil {
					t.Errorf("Write() = %v, want nil", err)
					return
				}
			}
		}(writer)
	}
	wg.Wait()

	total := writers * perWriter
	if got := buffer.LastSeq(); got != uint64(total) {
		t.Fatalf("LastSeq() = %d, want %d", got, total)
	}

	lines := buffer.Lines(0)
	if len(lines) != logCapacity {
		t.Fatalf("Lines(0) returned %d lines, want the capacity %d", len(lines), logCapacity)
	}
	for i := 1; i < len(lines); i++ {
		if lines[i].Seq != lines[i-1].Seq+1 {
			t.Fatalf("sequence numbers are not contiguous at %d: %d then %d", i, lines[i-1].Seq, lines[i].Seq)
		}
	}
}
