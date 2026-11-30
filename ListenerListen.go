package wlgows

import (
	"errors"
	"time"
)

/*
Listen reads frames and routes them to the hooks, blocking until a read fails, a
frame breaks a rule, or PauseListen is called.

A pause returns whatever it was given, so nil means someone ended the run and
had nothing to report, and anything else is theirs rather than the protocol's —
a shutdown signal, a deadline your own timer kept, a rule this package does not
know about.

A pause and a failed read are often one event — closing the connection is what
wakes the read — so those two come back joined, and errors.Is finds either. A nil
pause leaves just the read error, since errors.Join drops nils: nil means the run
ended as asked and nothing else went wrong.

Every return leaves the connection open — see the type comment. A returned error
is a reason to close, never a sign that Listen already did.

Calling it again after a pause resumes where it left off: a fragmented message
half assembled when you paused is still open. Resume only when Listen returned
exactly the error you paused with (==): a pause joined with a read error may
have stopped in the middle of a frame. Pause with a non-nil error of your own:
RFC6455CloseHook pauses with nil.

After PauseListen, Listen might not return at once: it can still be waiting in
its read for the next frame. Until it returns, another Listen gets
ErrListenerIsListening.
*/
func (l *Listener) Listen() error {
	framesDI := listenFramesDI{
		timeNow:             time.Now,
		validateFrameHeader: l.validateFrameHeader,
		routeFrame:          l.routeFrame,
	}
	return l.listen(listenDI{
		listenFrames: func(pauseChan <-chan error) error {
			return l.listenFrames(pauseChan, framesDI)
		},
	})
}

// listenDI holds the loop, so a test can put a fake loop in its place and
// check what listen does before and after it. The locks are not here: they are
// on the Listener, and a test substitutes them there.
type listenDI struct {
	listenFrames func(pauseChan <-chan error) error
}

/*
listen holds listenLocker until the loop returns.

Two loops on one connection would each take an arbitrary subset of the frames,
so a second Listen is refused.
*/
func (l *Listener) listen(di listenDI) error {
	l.pauseLocker.Lock()
	if !l.listenLocker.TryLock() {
		l.pauseLocker.Unlock()
		return ErrListenerIsListening
	}
	// The waiting pause was sent before this Listen took pauseLocker, so it is
	// not for this Listen. Dropping it keeps PauseListen's promise: when
	// nothing is listening, it does nothing.
	select {
	case <-l.pauseChan:
	default:
	}
	// Not deferred: held for the whole loop, it would block every PauseListen.
	l.pauseLocker.Unlock()
	defer l.listenLocker.Unlock()

	// Nil when NewListener was given a nil conn. Reading from it would panic on
	// the first frame.
	if l.conn == nil {
		return ErrListenerConnIsNil
	}
	return di.listenFrames(l.pauseChan)
}

// listenFramesDI is every step the loop takes on a frame. The conn is not here
// because the Listener already carries it — a scripted conn is what feeds the
// loop its frames. timeNow is the only value that is not deterministic.
type listenFramesDI struct {
	timeNow             func() time.Time
	validateFrameHeader func(f *Frame) error
	routeFrame          func(f *Frame) error
}

/*
listenFrames reads and routes until a read fails, a frame breaks a rule, or a
pause arrives.

The pause is only noticed between frames, since the rest of the time this is
parked inside the read. A frame already read is routed first —
the loop finishes what it started, and only then sees the pause.
*/
func (l *Listener) listenFrames(pauseChan <-chan error, di listenFramesDI) error {
	for {
		select {
		case err := <-pauseChan:
			return err
		default:
		}

		// Read per frame rather than once before the loop, which is what lets a
		// timeout set mid run land on the next frame instead of the next Listen.
		frameReadTimeout := l.GetConfig().FrameReadTimeout

		// Set before every frame. With 0, the zero time clears the last
		// deadline, so none is left over from an earlier timeout.
		deadline := time.Time{}
		if frameReadTimeout > 0 {
			deadline = di.timeNow().Add(frameReadTimeout)
		}
		if err := l.conn.SetReadDeadline(deadline); err != nil {
			// Fails on a closed connection too, so a pause may be waiting.
			return joinWaitingPause(pauseChan, err)
		}

		// One read lock for the whole frame, released before routing so no hook
		// runs under it.
		l.conn.LockRead()
		f, err := l.conn.GetNextFrameHeader()
		if err == nil {
			// Judged by its header, before the payload is allocated.
			if ruleErr := di.validateFrameHeader(f); ruleErr != nil {
				l.conn.UnlockRead()
				return ruleErr // validateFrameHeader refused the frame: never joined with a pause
			}
			err = l.conn.ReadFramePayload(f)
		}
		l.conn.UnlockRead()
		if err != nil {
			return joinWaitingPause(pauseChan, err)
		}
		if err := di.routeFrame(f); err != nil {
			return err
		}
	}
}

/*
joinWaitingPause returns err joined with the pause waiting in pauseChan, or err
alone when none is waiting.

A pause and the read error it caused are usually one event: closing the
connection is what woke the read. Joining them keeps the caller's reason
without hiding what the socket did, and errors.Is finds either. A nil pause
leaves just err, since Join drops nils.
*/
func joinWaitingPause(pauseChan <-chan error, err error) error {
	select {
	case pauseErr := <-pauseChan:
		return errors.Join(pauseErr, err)
	default:
		return err
	}
}

/*
PauseListen ends the read loop, and Listen returns err. Pass nil to stop without
reporting anything. Safe from another goroutine, and safe to call when nothing
is listening, where it does nothing, and err is dropped.

Listen returns the error of the first PauseListen its loop sees. A later
PauseListen is dropped with its error, so it cannot replace the first.

err may not come back alone. Closing the connection is what wakes a parked read,
so a pause and the read error it caused are often one event, and Listen returns
them joined — errors.Is finds either. Call PauseListen before you close the
connection, or the read error may come back alone. A frame that breaks a rule is
not joined: it is what Listen reports, since a pause cannot make it conforming.

The pause is only noticed between frames, because the loop spends its time
parked inside the read. On a silent peer this returns at once while the read
stays blocked until a frame arrives, FrameReadTimeout runs out, or you close
the connection.
*/
func (l *Listener) PauseListen(err error) {
	l.pauseLocker.Lock()
	defer l.pauseLocker.Unlock()

	// The send never blocks: when a pause is already waiting, this one is
	// dropped.
	select {
	case l.pauseChan <- err:
	default:
	}
}
