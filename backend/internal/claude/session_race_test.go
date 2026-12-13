package claude

import (
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type fakeRWC struct{}

func (fakeRWC) Read(p []byte) (int, error)  { return 0, io.EOF }
func (fakeRWC) Write(p []byte) (int, error) { return len(p), nil }
func (fakeRWC) Close() error                { return nil }

// blockingRWC blocks in Read until Close is called, then reports EOF. It lets a
// test hold the PTY reader inside Read while another goroutine clears the PTY.
type blockingRWC struct {
	closed chan struct{}
	once   sync.Once
}

func (b *blockingRWC) Read(p []byte) (int, error) {
	<-b.closed
	return 0, io.EOF
}
func (b *blockingRWC) Write(p []byte) (int, error) { return len(p), nil }
func (b *blockingRWC) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

// TestClaudeSession_PTYAccessorsAreRaceFree pins the locking contract for the
// PTY and DaemonShort fields: the accessors (HasLivePTY, GetPTY,
// GetDaemonShort) and the sole post-publication writer (ClearPTY, used by
// ShutdownWorker and the PTY reader's teardown) all take s.mu. Before this,
// ShutdownWorker nil-ed the fields under the manager's m.mu while readers used
// s.mu or no lock at all, a data race that `go test -race` flags. This test
// covers the accessors against ClearPTY; the PTY reader loop is covered
// separately by TestStartPTYReader_SurvivesConcurrentClearPTY. Run with -race.
func TestClaudeSession_PTYAccessorsAreRaceFree(t *testing.T) {
	s := &ClaudeSession{PTY: fakeRWC{}, DaemonShort: "abc12345"}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = s.HasLivePTY()
				_ = s.GetDaemonShort()
				_ = s.GetPTY()
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			s.ClearPTY()
		}
	}()

	time.Sleep(20 * time.Millisecond)
	close(stop)
	wg.Wait()

	if s.HasLivePTY() {
		t.Fatal("PTY should be cleared after ClearPTY")
	}
	if s.GetDaemonShort() != "" {
		t.Fatal("DaemonShort should be cleared after ClearPTY")
	}
}

// TestStartPTYReader_SurvivesConcurrentClearPTY exercises the one PTY reader
// that cannot hold s.mu while blocked in Read. The reader snapshots the PTY
// once via GetPTY, so a concurrent ClearPTY (e.g. ShutdownWorker's 2s-timeout
// escape hatch firing while the reader is still blocked) must not turn the
// loop into an unlocked field re-read or a nil dereference: the captured conn
// keeps working and the loop exits only when the conn is closed. Run with
// -race; a regression to reading session.PTY directly in the loop would be
// both a reported race and a panic here.
func TestStartPTYReader_SurvivesConcurrentClearPTY(t *testing.T) {
	conn := &blockingRWC{closed: make(chan struct{})}
	s := &ClaudeSession{ID: "reader-test", PTY: conn, DaemonShort: "short123"}

	done := make(chan struct{})
	go func() {
		startPTYReader(s, slog.New(slog.NewTextHandler(io.Discard, nil)))
		close(done)
	}()

	// Hammer ClearPTY while the reader is blocked inside conn.Read.
	for i := 0; i < 200; i++ {
		s.ClearPTY()
	}

	// Let the reader observe the cleared field (it must not) then release it.
	conn.Close()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("PTY reader did not exit after conn close")
	}
}
