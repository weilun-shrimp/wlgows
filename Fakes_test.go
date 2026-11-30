package wlgows

import (
	"bytes"
	"io"
	"net"
	"time"
)

/*
Shared test doubles.

fakeConn is an in-memory net.Conn: reads drain readBuf, writes accumulate in
writeBuf. It lets every Conn path run without a socket.
*/
type fakeConn struct {
	readBuf  *bytes.Buffer
	writeBuf *bytes.Buffer
	readErr  error
	writeErr error
	closeErr error
	closed   bool
	onWrite  func() // called at the top of Write, before writeErr is checked
}

func newFakeConn(readData []byte) *fakeConn {
	return &fakeConn{
		readBuf:  bytes.NewBuffer(readData),
		writeBuf: &bytes.Buffer{},
	}
}

func (conn *fakeConn) Read(data []byte) (int, error) {
	if conn.readErr != nil {
		return 0, conn.readErr
	}
	if conn.readBuf.Len() == 0 {
		return 0, io.EOF
	}
	return conn.readBuf.Read(data)
}

func (conn *fakeConn) Write(data []byte) (int, error) {
	if conn.onWrite != nil {
		conn.onWrite()
	}
	if conn.writeErr != nil {
		return 0, conn.writeErr
	}
	return conn.writeBuf.Write(data)
}

func (conn *fakeConn) Close() error {
	conn.closed = true
	return conn.closeErr
}

func (conn *fakeConn) written() []byte { return conn.writeBuf.Bytes() }

type fakeAddr struct{}

func (fakeAddr) Network() string { return "fake" }
func (fakeAddr) String() string  { return "fake://addr" }

func (conn *fakeConn) LocalAddr() net.Addr                { return fakeAddr{} }
func (conn *fakeConn) RemoteAddr() net.Addr               { return fakeAddr{} }
func (conn *fakeConn) SetDeadline(t time.Time) error      { return nil }
func (conn *fakeConn) SetReadDeadline(t time.Time) error  { return nil }
func (conn *fakeConn) SetWriteDeadline(t time.Time) error { return nil }

// fakeFuncLocker runs lock, unlock and tryLock, so a test can record each call
// in the same steps as the code's other calls. Set the ones the code under
// test calls.
type fakeFuncLocker struct {
	lock    func()
	unlock  func()
	tryLock func() bool
}

func (locker fakeFuncLocker) Lock()         { locker.lock() }
func (locker fakeFuncLocker) Unlock()       { locker.unlock() }
func (locker fakeFuncLocker) TryLock() bool { return locker.tryLock() }

// fakeFuncReadCloser runs its funcs, so a test can record each call. It is an
// io.ReadCloser. Set the ones the code under test calls.
type fakeFuncReadCloser struct {
	readFunc  func(p []byte) (int, error)
	closeFunc func() error
}

func (r *fakeFuncReadCloser) Read(p []byte) (int, error) { return r.readFunc(p) }
func (r *fakeFuncReadCloser) Close() error               { return r.closeFunc() }

// fakeFuncDeflater runs its funcs, so a test can record each call. It is a
// connContextDeflater, and so every deflater interface. Set the ones the code
// under test calls.
type fakeFuncDeflater struct {
	deflateFunc             func(data []byte, level int) ([]byte, error)
	releaseResultBufferFunc func()
	resultBufferCapFunc     func() int
	dropContextFunc         func()
}

func (d fakeFuncDeflater) deflate(data []byte, level int) ([]byte, error) {
	return d.deflateFunc(data, level)
}
func (d fakeFuncDeflater) releaseResultBuffer() { d.releaseResultBufferFunc() }
func (d fakeFuncDeflater) resultBufferCap() int { return d.resultBufferCapFunc() }
func (d fakeFuncDeflater) dropContext()         { d.dropContextFunc() }

// fakeIOWriter is a plain io.Writer double: it records what it's given and can
// be told to fail, for callers that only need io.Writer rather than the
// net.Conn-shaped fakeConn.
type fakeIOWriter struct {
	bytes.Buffer
	err error
}

func (w *fakeIOWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	return w.Buffer.Write(p)
}

// fakeIOReader is a plain io.Reader double: it reads from an embedded
// bytes.Reader and can be told to fail, for callers that only need io.Reader
// rather than the net.Conn-shaped fakeConn. Its zero value reads io.EOF
// immediately, same as fakeConn with nil read data.
type fakeIOReader struct {
	bytes.Reader
	err error
}

func (r *fakeIOReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	return r.Reader.Read(p)
}

// fixedRandRead builds a randRead replacement that fills the buffer with a
// repeating pattern, making every key/mask deterministic.
func fixedRandRead(pattern ...byte) func(data []byte) (int, error) {
	return func(data []byte) (int, error) {
		for i := range data {
			data[i] = pattern[i%len(pattern)]
		}
		return len(data), nil
	}
}

// fakeGetFrameHeaderFromReaderBufioReader runs peek and discard, so a test can
// script the header and record each call. Set the ones the test reaches.
type fakeGetFrameHeaderFromReaderBufioReader struct {
	peek    func(n int) ([]byte, error)
	discard func(n int) (int, error)
}

func (reader fakeGetFrameHeaderFromReaderBufioReader) Peek(n int) ([]byte, error) {
	return reader.peek(n)
}
func (reader fakeGetFrameHeaderFromReaderBufioReader) Discard(n int) (int, error) {
	return reader.discard(n)
}
