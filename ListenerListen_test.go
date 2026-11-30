package wlgows

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

/*
listen takes pauseLocker around TryLock and the drop of the waiting pause, then
holds listenLocker until listenFrames returns. A missed Unlock makes every later
Listen return ErrListenerIsListening, or blocks every PauseListen, so the
recorded lock steps are what make it visible.
*/
func TestListenerListen(t *testing.T) {
	t.Run("order", func(t *testing.T) {
		var steps []string
		pauseChan := make(chan error, 1)
		l := &Listener{conn: &fakeListenerConn{}, pauseChan: pauseChan}
		l.pauseLocker = fakeFuncLocker{
			lock:   func() { steps = append(steps, "pause lock") },
			unlock: func() { steps = append(steps, "pause unlock") },
		}
		l.listenLocker = fakeFuncLocker{
			tryLock: func() bool {
				steps = append(steps, "listen try lock")
				return true
			},
			unlock: func() { steps = append(steps, "listen unlock") },
		}
		var gotListenFramesPauseChan <-chan error

		err := l.listen(listenDI{
			listenFrames: func(listenFramesPauseChan <-chan error) error {
				steps = append(steps, "listenFrames")
				gotListenFramesPauseChan = listenFramesPauseChan
				return nil
			},
		})

		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		// pauseLocker is given back before listenFrames, so a hook can pause.
		// listenLocker is held until listenFrames returns.
		want_steps := []string{"pause lock", "listen try lock", "pause unlock", "listenFrames", "listen unlock"}
		if !slices.Equal(steps, want_steps) {
			t.Errorf("steps %q, want %q", steps, want_steps)
		}
		// listenFrames has to watch the channel PauseListen sends on, and
		// listen must not replace it.
		if gotListenFramesPauseChan != pauseChan || l.pauseChan != pauseChan {
			t.Error("listenFrames was not given the Listener's own pauseChan")
		}
	})

	// A refused TryLock returns ErrListenerIsListening, gives pauseLocker back,
	// and leaves the waiting pause.
	t.Run("already listening", func(t *testing.T) {
		var steps []string
		l := &Listener{pauseChan: make(chan error, 1)}
		l.pauseLocker = fakeFuncLocker{
			lock:   func() { steps = append(steps, "pause lock") },
			unlock: func() { steps = append(steps, "pause unlock") },
		}
		l.listenLocker = fakeFuncLocker{
			tryLock: func() bool {
				steps = append(steps, "listen try lock")
				return false
			},
			unlock: func() {
				steps = append(steps, "listen unlock")
				t.Error("Unlock was called, but TryLock failed")
			},
		}
		l.pauseChan <- errors.New("for the Listen that holds the lock")

		// conn is left nil on purpose: the refusal has to come first, so a
		// Listener already running is never reported as having no conn.
		err := l.listen(listenDI{
			listenFrames: func(<-chan error) error {
				steps = append(steps, "listenFrames")
				return nil
			},
		})

		if !errors.Is(err, ErrListenerIsListening) {
			t.Errorf("err = %v, want ErrListenerIsListening", err)
		}
		want_steps := []string{"pause lock", "listen try lock", "pause unlock"}
		if !slices.Equal(steps, want_steps) {
			t.Errorf("steps %q, want %q", steps, want_steps)
		}
		// The pause belongs to the Listen that holds the lock, so a refused
		// Listen must leave it.
		if len(l.pauseChan) != 1 {
			t.Errorf("%d pause(s) waiting, want 1: a refused Listen must not drain it", len(l.pauseChan))
		}
	})

	// A Listener built by NewListener with a nil conn reaches here with nothing
	// to read from.
	t.Run("nil conn", func(t *testing.T) {
		var steps []string
		l := &Listener{pauseChan: make(chan error, 1)}
		l.pauseLocker = fakeFuncLocker{
			lock:   func() { steps = append(steps, "pause lock") },
			unlock: func() { steps = append(steps, "pause unlock") },
		}
		l.listenLocker = fakeFuncLocker{
			tryLock: func() bool {
				steps = append(steps, "listen try lock")
				return true
			},
			unlock: func() { steps = append(steps, "listen unlock") },
		}

		err := l.listen(listenDI{
			listenFrames: func(<-chan error) error {
				steps = append(steps, "listenFrames")
				return nil
			},
		})

		if !errors.Is(err, ErrListenerConnIsNil) {
			t.Errorf("err = %v, want ErrListenerConnIsNil", err)
		}
		want_steps := []string{"pause lock", "listen try lock", "pause unlock", "listen unlock"}
		if !slices.Equal(steps, want_steps) {
			t.Errorf("steps %q, want %q", steps, want_steps)
		}
	})

	// A pause sent before Listen was called is not for this Listen. It is
	// dropped before pauseLocker is given back, so no PauseListen can land in
	// between.
	t.Run("drops a waiting pause", func(t *testing.T) {
		var steps []string
		l := &Listener{conn: &fakeListenerConn{}, pauseChan: make(chan error, 1)}
		l.pauseLocker = fakeFuncLocker{
			lock: func() {
				step := fmt.Sprintf("pause lock, %d pause(s) waiting", len(l.pauseChan))
				steps = append(steps, step)
			},
			unlock: func() {
				step := fmt.Sprintf("pause unlock, %d pause(s) waiting", len(l.pauseChan))
				steps = append(steps, step)
			},
		}
		l.listenLocker = fakeFuncLocker{
			tryLock: func() bool {
				step := fmt.Sprintf("listen try lock, %d pause(s) waiting", len(l.pauseChan))
				steps = append(steps, step)
				return true
			},
			unlock: func() { steps = append(steps, "listen unlock") },
		}
		l.pauseChan <- errors.New("sent before Listen")

		err := l.listen(listenDI{
			listenFrames: func(<-chan error) error {
				steps = append(steps, "listenFrames")
				return nil
			},
		})

		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		// The pause is still waiting at Lock and TryLock, and gone at Unlock:
		// the drop happens while pauseLocker is held.
		want_steps := []string{
			"pause lock, 1 pause(s) waiting",
			"listen try lock, 1 pause(s) waiting",
			"pause unlock, 0 pause(s) waiting",
			"listenFrames",
			"listen unlock",
		}
		if !slices.Equal(steps, want_steps) {
			t.Errorf("steps %q, want %q", steps, want_steps)
		}
	})

	// Resuming must find the message the pause left open. If listen reset it,
	// the next continuation frame would be refused with
	// ErrContinuationFrameWithoutMsg.
	t.Run("keeps the open message when resuming", func(t *testing.T) {
		first_frame := &Frame{Opcode: OpcodeText, RSV1: true, PayloadData: []byte("he")}
		l := NewListener(&fakeListenerConn{}, NewListenerConfig{})
		l.currentDataFrames = DataFrames{first_frame}
		l.currentDataFrameCount = 1
		l.currentDataFramesSize = 4
		l.currentDataFrameOpcode = OpcodeText
		l.currentDataFramesDeflated = true

		err := l.listen(listenDI{
			listenFrames: func(<-chan error) error { return nil },
		})

		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		if len(l.currentDataFrames) != 1 || l.currentDataFrames[0] != first_frame {
			t.Errorf("currentDataFrames = %v, want only the first frame", l.currentDataFrames)
		}
		if l.currentDataFrameCount != 1 || l.currentDataFramesSize != 4 {
			t.Errorf("currentDataFrameCount = %d, currentDataFramesSize = %d, want 1 and 4",
				l.currentDataFrameCount, l.currentDataFramesSize)
		}
		if l.currentDataFrameOpcode != OpcodeText || !l.currentDataFramesDeflated {
			t.Errorf("currentDataFrameOpcode = %#x, currentDataFramesDeflated = %v, want text and true",
				l.currentDataFrameOpcode, l.currentDataFramesDeflated)
		}
	})

	// The Unlock is deferred, so it runs however listenFrames ends. Without
	// it, after a failed listenFrames every later Listen gets
	// ErrListenerIsListening.
	t.Run("listenFrames fails", func(t *testing.T) {
		listenFramesErr := errors.New("read failed")
		var steps []string
		l := &Listener{conn: &fakeListenerConn{}, pauseChan: make(chan error, 1)}
		l.pauseLocker = fakeFuncLocker{
			lock:   func() { steps = append(steps, "pause lock") },
			unlock: func() { steps = append(steps, "pause unlock") },
		}
		l.listenLocker = fakeFuncLocker{
			tryLock: func() bool {
				steps = append(steps, "listen try lock")
				return true
			},
			unlock: func() { steps = append(steps, "listen unlock") },
		}

		err := l.listen(listenDI{
			listenFrames: func(<-chan error) error {
				steps = append(steps, "listenFrames")
				return listenFramesErr
			},
		})

		if !errors.Is(err, listenFramesErr) {
			t.Errorf("err = %v, want %v", err, listenFramesErr)
		}
		want_steps := []string{"pause lock", "listen try lock", "pause unlock", "listenFrames", "listen unlock"}
		if !slices.Equal(steps, want_steps) {
			t.Errorf("steps %q, want %q", steps, want_steps)
		}
	})

	// processA's listenFrames blocks, the way a read waits for the next
	// frame. processB pauses and calls listen. processB must get
	// ErrListenerIsListening. processA's listenFrames must still find
	// processB's pause in pauseChan, and processA's listen must return it.
	// The gap between TryLock and the drop is checked by the lock steps
	// above, since a test cannot hit it on purpose.
	t.Run("paused, but listenFrames has not returned", func(t *testing.T) {
		l := NewListener(&fakeListenerConn{}, NewListenerConfig{})
		processB_pause_err := errors.New("processB paused")

		processA_listen_returned := make(chan error, 1)
		// Gets a value once processA is in listenFrames.
		processA_listening := make(chan struct{})
		processA_read_blocker := make(chan struct{})

		// processA
		go func() {
			processA_listen_returned <- l.listen(listenDI{
				listenFrames: func(pauseChan <-chan error) error {
					processA_listening <- struct{}{}

					// Waits like a read for the next frame.
					<-processA_read_blocker
					select {
					case err := <-pauseChan:
						return err
					default:
						t.Error("processA found no pause: processB's listen drained it")
						return nil
					}
				},
			})
		}()

		// processB
		// Wait until processA is in listenFrames. If processA's listen returns
		// first, fail instead of waiting forever.
		select {
		case <-processA_listening:
		case err := <-processA_listen_returned:
			t.Fatalf("processA's listen returned %v before listenFrames ran", err)
		}
		l.PauseListen(processB_pause_err) // send the pause to processA
		if err := l.listen(listenDI{
			listenFrames: func(<-chan error) error {
				t.Error("processB's listen ran listenFrames")
				return nil
			},
		}); !errors.Is(err, ErrListenerIsListening) {
			t.Errorf("processB's listen = %v, want ErrListenerIsListening", err)
		}

		close(processA_read_blocker) // let processA's listenFrames return
		if err := <-processA_listen_returned; !errors.Is(err, processB_pause_err) {
			t.Errorf("processA's listen = %v, want processB's pause", err)
		}

		// processA's listen has returned, so the refusal is over: processB
		// can now listen.
		processB_listen_frames_ran := false
		if err := l.listen(listenDI{
			listenFrames: func(<-chan error) error {
				processB_listen_frames_ran = true
				return nil
			},
		}); err != nil {
			t.Errorf("processB's second listen = %v, want nil", err)
		}
		if !processB_listen_frames_ran {
			t.Error("processB's second listen did not run listenFrames")
		}
	})

	// PauseListen with nothing listening does nothing: the next Listen is not
	// stopped by it.
	t.Run("a pause with nothing listening", func(t *testing.T) {
		l := NewListener(&fakeListenerConn{}, NewListenerConfig{})

		l.PauseListen(errors.New("nothing is listening"))
		err := l.listen(listenDI{
			listenFrames: func(pauseChan <-chan error) error {
				if len(pauseChan) != 0 {
					t.Errorf("%d pause(s) waiting, want 0", len(pauseChan))
				}
				return nil
			},
		})

		if err != nil {
			t.Errorf("listen = %v, want nil", err)
		}
	})
}

// fakeListenerConn runs whatever each test sets. A nil lockRead, unlockRead or
// setReadDeadline does nothing; set the read steps the test reaches.
type fakeListenerConn struct {
	lockRead           func()
	unlockRead         func()
	getNextFrameHeader func() (*Frame, error)
	readFramePayload   func(frame *Frame) error
	setReadDeadline    func(t time.Time) error
}

func (conn *fakeListenerConn) LockRead() {
	if conn.lockRead != nil {
		conn.lockRead()
	}
}

func (conn *fakeListenerConn) UnlockRead() {
	if conn.unlockRead != nil {
		conn.unlockRead()
	}
}

func (conn *fakeListenerConn) GetNextFrameHeader() (*Frame, error) {
	return conn.getNextFrameHeader()
}

func (conn *fakeListenerConn) ReadFramePayload(frame *Frame) error {
	return conn.readFramePayload(frame)
}

func (conn *fakeListenerConn) SetReadDeadline(t time.Time) error {
	if conn.setReadDeadline != nil {
		return conn.setReadDeadline(t)
	}
	return nil
}

/*
listenFrames is the read loop, so these drive it with every step stubbed: what
it reads, what it validates, what it routes, and when it gives up.

A conn whose frames run out returns drained, which is what ends a run that is
not paused or failed some other way.
*/
func TestListenerListenFrames(t *testing.T) {
	drained := errors.New("drained")

	// listenerFramesDI with every step succeeding, for a test to override one.
	workingDI := func() listenFramesDI {
		return listenFramesDI{
			timeNow:             time.Now,
			validateFrameHeader: func(*Frame) error { return nil },
			routeFrame:          func(*Frame) error { return nil },
		}
	}

	// The pause is checked before the read, so a Listener paused between frames
	// never blocks on one more.
	t.Run("a nil pause", func(t *testing.T) {
		conn := &fakeListenerConn{
			lockRead: func() { t.Error("read after being paused") },
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		pauseChan := make(chan error, 1)
		pauseChan <- nil // PauseListen(nil)

		if err := listener.listenFrames(pauseChan, workingDI()); err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	})

	/*
		A pause and a failed read are usually the same event — closing the
		connection is what wakes the read — so both come back joined rather than
		one hiding the other. The pause lands inside the read, the one moment it
		can meet the read error it caused.
	*/
	t.Run("a pause joins the read error it caused", func(t *testing.T) {
		readErr := errors.New("use of closed network connection")
		pauseErr := errors.New("shutting down")
		pauseChan := make(chan error, 1)
		conn := &fakeListenerConn{
			getNextFrameHeader: func() (*Frame, error) {
				pauseChan <- pauseErr // PauseListen, mirrored
				return nil, readErr
			},
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		err := listener.listenFrames(pauseChan, workingDI())

		if !errors.Is(err, pauseErr) {
			t.Errorf("err = %v, want the pause reason in it", err)
		}
		if !errors.Is(err, readErr) {
			t.Errorf("err = %v, want the read error in it too", err)
		}
	})

	// Closing the connection after PauseListen can fail SetReadDeadline before
	// the read starts. The pause is joined there too, so its reason is kept.
	t.Run("a pause joins the SetReadDeadline error", func(t *testing.T) {
		deadlineErr := errors.New("use of closed network connection")
		pauseErr := errors.New("shutting down")
		pauseChan := make(chan error, 1)
		conn := &fakeListenerConn{
			setReadDeadline: func(time.Time) error {
				pauseChan <- pauseErr // PauseListen, mirrored
				return deadlineErr
			},
			lockRead: func() { t.Error("read after SetReadDeadline failed") },
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		err := listener.listenFrames(pauseChan, workingDI())

		if !errors.Is(err, pauseErr) {
			t.Errorf("err = %v, want the pause reason in it", err)
		}
		if !errors.Is(err, deadlineErr) {
			t.Errorf("err = %v, want the SetReadDeadline error in it too", err)
		}
	})

	// A frame validateFrameHeader refused is what Listen reports: a pause cannot
	// make it conforming, so the two are never joined.
	t.Run("a frame validateFrameHeader refused is not joined with a pause", func(t *testing.T) {
		pauseErr := errors.New("shutting down")
		pauseChan := make(chan error, 1)
		conn := &fakeListenerConn{
			getNextFrameHeader: func() (*Frame, error) {
				pauseChan <- pauseErr // PauseListen, mirrored
				return &Frame{Opcode: OpcodeText}, nil
			},
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}
		di := workingDI()
		di.validateFrameHeader = func(*Frame) error { return ErrReservedBitsSet }

		err := listener.listenFrames(pauseChan, di)

		if !errors.Is(err, ErrReservedBitsSet) {
			t.Errorf("err = %v, want %v", err, ErrReservedBitsSet)
		}
		if errors.Is(err, pauseErr) {
			t.Errorf("err = %v, want the pause left out", err)
		}
	})

	// Join drops nils, so a pause with nothing to report leaves the socket's own
	// error rather than turning a dead connection into a clean stop.
	t.Run("a nil pause leaves the read error alone", func(t *testing.T) {
		readErr := errors.New("connection reset")
		pauseChan := make(chan error, 1)
		conn := &fakeListenerConn{
			getNextFrameHeader: func() (*Frame, error) {
				pauseChan <- nil // PauseListen(nil)
				return nil, readErr
			},
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		if err := listener.listenFrames(pauseChan, workingDI()); !errors.Is(err, readErr) {
			t.Errorf("err = %v, want %v", err, readErr)
		}
	})

	// A pause carries the pauser's reason, which is what the run returns instead
	// of nil — the whole point of the channel holding an error.
	t.Run("pauseChan carrying an error", func(t *testing.T) {
		want := errors.New("shutting down")
		conn := &fakeListenerConn{
			lockRead: func() { t.Error("read after being paused") },
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		pauseChan := make(chan error, 1)
		pauseChan <- want

		if err := listener.listenFrames(pauseChan, workingDI()); !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
	})

	t.Run("order", func(t *testing.T) {
		frames := []*Frame{{Opcode: OpcodeText}, {Opcode: OpcodeBinary}}
		conn := &fakeListenerConn{
			getNextFrameHeader: func() (*Frame, error) {
				if len(frames) == 0 {
					return nil, drained
				}
				frame := frames[0]
				frames = frames[1:]
				return frame, nil
			},
			readFramePayload: func(*Frame) error { return nil },
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		var steps []string
		di := workingDI()
		di.validateFrameHeader = func(*Frame) error { steps = append(steps, "validateFrameHeader"); return nil }
		di.routeFrame = func(*Frame) error { steps = append(steps, "routeFrame"); return nil }

		if err := listener.listenFrames(make(chan error, 1), di); !errors.Is(err, drained) {
			t.Fatalf("err = %v, want drained", err)
		}
		want := "validateFrameHeader,routeFrame,validateFrameHeader,routeFrame"
		if got := strings.Join(steps, ","); got != want {
			t.Errorf("steps = %s, want %s", got, want)
		}
	})

	/*
		One read lock covers the whole frame, header and payload, so no other
		reader takes bytes between the two steps. The header is judged before
		the payload is read, and the lock is released before routeFrame, so no
		hook runs under it.
	*/
	t.Run("one frame read whole", func(t *testing.T) {
		frame := &Frame{Opcode: OpcodeText}
		var steps []string
		headerReads := 0
		conn := &fakeListenerConn{
			lockRead:   func() { steps = append(steps, "lock") },
			unlockRead: func() { steps = append(steps, "unlock") },
			getNextFrameHeader: func() (*Frame, error) {
				steps = append(steps, "header")
				headerReads++
				if headerReads > 1 { // one frame, then the stream ends
					return nil, drained
				}
				return frame, nil
			},
			readFramePayload: func(payloadFrame *Frame) error {
				if payloadFrame != frame {
					t.Error("the payload was read into another frame")
				}
				steps = append(steps, "payload")
				return nil
			},
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}
		di := workingDI()
		di.validateFrameHeader = func(*Frame) error { steps = append(steps, "validate"); return nil }
		di.routeFrame = func(*Frame) error { steps = append(steps, "route"); return nil }

		listener.listenFrames(make(chan error, 1), di)
		want := "lock,header,validate,payload,unlock,route,lock,header,unlock"
		if got := strings.Join(steps, ","); got != want {
			t.Errorf("steps = %s, want %s", got, want)
		}
	})

	// A frame refused by its header is never allocated, and the lock is still
	// released.
	t.Run("a frame validateFrameHeader refuses has no payload read", func(t *testing.T) {
		var steps []string
		conn := &fakeListenerConn{
			lockRead:           func() { steps = append(steps, "lock") },
			unlockRead:         func() { steps = append(steps, "unlock") },
			getNextFrameHeader: func() (*Frame, error) { return &Frame{Opcode: OpcodeText}, nil },
			readFramePayload: func(*Frame) error {
				t.Error("the payload of a refused frame was read")
				return nil
			},
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		di := workingDI()
		di.validateFrameHeader = func(*Frame) error { return ErrReservedBitsSet }

		if err := listener.listenFrames(make(chan error, 1), di); !errors.Is(err, ErrReservedBitsSet) {
			t.Errorf("err = %v, want %v", err, ErrReservedBitsSet)
		}
		if got := strings.Join(steps, ","); got != "lock,unlock" {
			t.Errorf("steps = %s, want lock,unlock", got)
		}
	})

	// A failed header read still releases the lock, and reads no payload.
	t.Run("a failed header read releases the lock", func(t *testing.T) {
		var steps []string
		conn := &fakeListenerConn{
			lockRead:           func() { steps = append(steps, "lock") },
			unlockRead:         func() { steps = append(steps, "unlock") },
			getNextFrameHeader: func() (*Frame, error) { return nil, drained },
			readFramePayload: func(*Frame) error {
				t.Error("a payload was read after the header read failed")
				return nil
			},
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		if err := listener.listenFrames(make(chan error, 1), workingDI()); !errors.Is(err, drained) {
			t.Errorf("err = %v, want drained", err)
		}
		if got := strings.Join(steps, ","); got != "lock,unlock" {
			t.Errorf("steps = %s, want lock,unlock", got)
		}
	})

	// A failed payload read still releases the lock.
	t.Run("a failed payload read releases the lock", func(t *testing.T) {
		var steps []string
		conn := &fakeListenerConn{
			lockRead:           func() { steps = append(steps, "lock") },
			unlockRead:         func() { steps = append(steps, "unlock") },
			getNextFrameHeader: func() (*Frame, error) { return &Frame{Opcode: OpcodeText}, nil },
			readFramePayload:   func(*Frame) error { return drained },
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

		if err := listener.listenFrames(make(chan error, 1), workingDI()); !errors.Is(err, drained) {
			t.Errorf("err = %v, want drained", err)
		}
		if got := strings.Join(steps, ","); got != "lock,unlock" {
			t.Errorf("steps = %s, want lock,unlock", got)
		}
	})

	// The deadline is set before each frame: now plus FrameReadTimeout, or the
	// zero time when it is 0. The zero time clears the last deadline, so one an
	// earlier FrameReadTimeout set is not left on the connection.
	t.Run("FrameReadTimeout", func(t *testing.T) {
		fixed := time.Unix(1000, 0)
		tests := []struct {
			name             string
			frameReadTimeout time.Duration
			want             time.Time
		}{
			{
				name:             "30 seconds",
				frameReadTimeout: 30 * time.Second,
				want:             fixed.Add(30 * time.Second),
			},
			{
				name:             "0",
				frameReadTimeout: 0,
				want:             time.Time{},
			},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				var deadlines []time.Time
				conn := &fakeListenerConn{
					setReadDeadline: func(deadline time.Time) error {
						deadlines = append(deadlines, deadline)
						return nil
					},
					getNextFrameHeader: func() (*Frame, error) { return nil, drained },
				}
				listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}
				listener.config = ListenerConfig{FrameReadTimeout: test.frameReadTimeout}

				di := workingDI()
				di.timeNow = func() time.Time { return fixed }

				listener.listenFrames(make(chan error, 1), di)
				if len(deadlines) != 1 {
					t.Fatalf("SetReadDeadline called %d times, want 1", len(deadlines))
				}
				if !deadlines[0].Equal(test.want) {
					t.Errorf("deadline = %v, want %v", deadlines[0], test.want)
				}
			})
		}
	})

	// The timeout is read before each frame, so a change from a hook lands on
	// the next frame. A change to 0 clears the deadline the 30s timeout set, so
	// none is left on the connection.
	t.Run("FrameReadTimeout changed to 0 mid run", func(t *testing.T) {
		fixed := time.Unix(1000, 0)
		var deadlines []time.Time
		headerReads := 0
		conn := &fakeListenerConn{
			setReadDeadline: func(deadline time.Time) error {
				deadlines = append(deadlines, deadline)
				return nil
			},
			getNextFrameHeader: func() (*Frame, error) {
				headerReads++
				if headerReads > 1 { // one frame, then the stream ends
					return nil, drained
				}
				return &Frame{Opcode: OpcodeText, FIN: true}, nil
			},
			readFramePayload: func(*Frame) error { return nil },
		}
		listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}
		listener.config = ListenerConfig{
			FrameReadTimeout: 30 * time.Second,
			Text: func(DataFrames) {
				listener.SetConfig(ListenerConfig{}) // FrameReadTimeout back to 0
			},
		}

		di := workingDI()
		di.timeNow = func() time.Time { return fixed }
		di.routeFrame = listener.routeFrame // the real routing, so the Text hook runs

		listener.listenFrames(make(chan error, 1), di)
		want := []time.Time{fixed.Add(30 * time.Second), {}}
		if !slices.EqualFunc(deadlines, want, time.Time.Equal) {
			t.Errorf("deadlines = %v, want %v", deadlines, want)
		}
	})

	// Every step can end the run, and the error has to arrive unchanged.
	t.Run("errors", func(t *testing.T) {
		want := errors.New("boom")
		tests := []struct {
			name  string
			setup func(*fakeListenerConn, *listenFramesDI)
		}{
			{"SetReadDeadline", func(conn *fakeListenerConn, _ *listenFramesDI) {
				conn.setReadDeadline = func(time.Time) error { return want }
			}},
			{"GetNextFrameHeader", func(conn *fakeListenerConn, _ *listenFramesDI) {
				conn.getNextFrameHeader = func() (*Frame, error) { return nil, want }
			}},
			{"ReadFramePayload", func(conn *fakeListenerConn, _ *listenFramesDI) {
				conn.readFramePayload = func(*Frame) error { return want }
			}},
			{"validateFrameHeader", func(_ *fakeListenerConn, di *listenFramesDI) {
				di.validateFrameHeader = func(*Frame) error { return want }
			}},
			{"routeFrame", func(_ *fakeListenerConn, di *listenFramesDI) {
				di.routeFrame = func(*Frame) error { return want }
			}},
		}
		for _, testCase := range tests {
			t.Run(testCase.name, func(t *testing.T) {
				conn := &fakeListenerConn{
					getNextFrameHeader: func() (*Frame, error) { return &Frame{}, nil },
					readFramePayload:   func(*Frame) error { return nil },
				}
				di := workingDI()
				testCase.setup(conn, &di)

				listener := &Listener{configLocker: &sync.Mutex{}, conn: conn}

				if err := listener.listenFrames(make(chan error, 1), di); !errors.Is(err, want) {
					t.Errorf("err = %v, want %v", err, want)
				}
			})
		}
	})
}

/*
PauseListen waits only for listen's short hold of pauseLocker, never for the
loop. So a hook can call it while Listen runs. pauseChan has room for one
pause: the first.
*/
func TestListenerPauseListen(t *testing.T) {
	// The send happens under pauseLocker, so it cannot land between listen's
	// TryLock and its drop of the waiting pause.
	t.Run("leaves the error waiting", func(t *testing.T) {
		want := errors.New("shutting down")
		var steps []string
		l := &Listener{pauseChan: make(chan error, 1)}
		l.pauseLocker = fakeFuncLocker{
			lock: func() {
				step := fmt.Sprintf("pause lock, %d pause(s) waiting", len(l.pauseChan))
				steps = append(steps, step)
			},
			unlock: func() {
				step := fmt.Sprintf("pause unlock, %d pause(s) waiting", len(l.pauseChan))
				steps = append(steps, step)
			},
		}

		l.PauseListen(want)

		// Empty at Lock, one waiting at Unlock: the send happens while
		// pauseLocker is held.
		want_steps := []string{"pause lock, 0 pause(s) waiting", "pause unlock, 1 pause(s) waiting"}
		if !slices.Equal(steps, want_steps) {
			t.Errorf("steps %q, want %q", steps, want_steps)
		}
		select {
		case got := <-l.pauseChan:
			if !errors.Is(got, want) {
				t.Errorf("pauseChan holds %v, want %v", got, want)
			}
		default:
			t.Error("nothing is waiting in pauseChan")
		}
	})

	// PauseListen(nil) stops with nothing to report, so nil is what waits.
	t.Run("nil", func(t *testing.T) {
		l := &Listener{pauseChan: make(chan error, 1), pauseLocker: &sync.Mutex{}}

		l.PauseListen(nil)

		select {
		case got := <-l.pauseChan:
			if got != nil {
				t.Errorf("pauseChan holds %v, want nil", got)
			}
		default:
			t.Error("nothing is waiting in pauseChan")
		}
	})

	// Listen returns the error of the first PauseListen. The second finds
	// pauseChan full, returns at once, and its error is dropped.
	t.Run("twice", func(t *testing.T) {
		first := errors.New("first")
		l := &Listener{pauseChan: make(chan error, 1), pauseLocker: &sync.Mutex{}}
		l.PauseListen(first)

		var steps []string
		l.pauseLocker = fakeFuncLocker{
			lock: func() {
				step := fmt.Sprintf("pause lock, %d pause(s) waiting", len(l.pauseChan))
				steps = append(steps, step)
			},
			unlock: func() {
				step := fmt.Sprintf("pause unlock, %d pause(s) waiting", len(l.pauseChan))
				steps = append(steps, step)
			},
		}
		l.PauseListen(errors.New("second")) // a blocking send would hang here

		// The dropped pause still gives pauseLocker back.
		want_steps := []string{"pause lock, 1 pause(s) waiting", "pause unlock, 1 pause(s) waiting"}
		if !slices.Equal(steps, want_steps) {
			t.Errorf("steps %q, want %q", steps, want_steps)
		}
		if len(l.pauseChan) != 1 {
			t.Fatalf("%d pause(s) waiting, want 1", len(l.pauseChan))
		}
		if got := <-l.pauseChan; !errors.Is(got, first) {
			t.Errorf("pauseChan holds %v, want the first PauseListen's error", got)
		}
	})
}
