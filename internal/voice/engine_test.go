package voice

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// With nothing reading the source, writes must fail at once instead of
// blocking the filter, and the pipe must hold only about 40 ms of sound.
func TestFIFODropsWhenFull(t *testing.T) {
	path := filepath.Join(t.TempDir(), "voice.fifo")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	fd, err := openFIFO(path)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)

	block := make([]byte, block*2)
	written, dropped := 0, 0
	start := time.Now()
	for range 100 {
		if _, err := unix.Write(fd, block); errors.Is(err, unix.EAGAIN) {
			dropped++
		} else if err != nil {
			t.Fatal(err)
		} else {
			written++
		}
	}
	if time.Since(start) > time.Second {
		t.Fatal("writes blocked")
	}
	if dropped == 0 {
		t.Error("nothing dropped with no reader")
	}
	if ms := written * 10; ms > 50 {
		t.Errorf("the pipe held %d ms of sound, want about 40", ms)
	}
}

func TestOpenFIFORejectsFiles(t *testing.T) {
	if _, err := openFIFO(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("opened a missing FIFO")
	}
}
