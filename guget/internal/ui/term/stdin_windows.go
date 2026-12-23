//go:build windows

package term

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// OpenStdinReader owns a duplicate of stdin and reads console input via
// ReadConsoleW. Two layers on Windows translate ^Z -> EOF and close
// the app on Ctrl+Z:
//  1. Go's internal/poll console wrapper (golang/go#3530) -- bypassed
//     by not using os.Stdin.Read.
//  2. The Win32 ReadFile path itself, at the ConDrv driver layer
//     (microsoft/terminal#4958) -- raw mode does not disable this.
//
// ReadConsoleW is the only documented API that never processes ^Z,
// so we use it and decode the UTF-16 result to UTF-8 bytes.
//
// The duplicate shares the existing console input buffer and its raw mode.
// Close cancels and joins an active native read without closing os.Stdin or
// restoring console modes; the runtime restores modes after its decoder exits.
//
// An idle reader waits on the input handle and a cancel event rather than
// inside ReadConsoleW. Cancelling a pending ReadConsoleW goes through the
// console host, which blocks while the host is busy writing output to a slow
// terminal; signaling the event does not involve the host.
func OpenStdinReader() (io.ReadCloser, error) {
	var handle windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.Handle(os.Stdin.Fd()), windows.CurrentProcess(), &handle, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, fmt.Errorf("duplicate console input: %w", err)
	}
	cancel, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("create console input cancel event: %w", err)
	}
	return &conInReader{h: handle, cancel: cancel}, nil
}

type conInReader struct {
	readMu     sync.Mutex
	mu         sync.Mutex
	closed     bool
	readThread windows.Handle
	readDone   chan struct{}
	cancel     windows.Handle
	// nativeRead is set while the read thread may be inside ReadConsoleW,
	// the only state in which Close must cancel synchronous I/O.
	nativeRead             bool
	closeOnce              sync.Once
	closeErr               error
	h                      windows.Handle
	wbuf                   [256]uint16
	buf                    []byte
	suppressPasteSynthesis atomic.Bool
	textDecoder            utf16InputDecoder
	readErr                error
}

// pasteEventThreshold is the minimum number of key-down events that
// must be queued simultaneously before we treat the burst as a paste.
// Normal typing rarely queues more than 1-2 events; a paste dumps all
// characters at once. 8 avoids false positives from fast typing or
// held-key repeat while still catching short multi-line pastes.
const pasteEventThreshold = 8

func (c *conInReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	c.readMu.Lock()
	defer c.readMu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return 0, io.EOF
	}
	// CancelSynchronousIo targets an OS thread, not a goroutine. Keep the
	// registering thread until the read and its cancellation are both finished.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var thread windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), windows.CurrentThread(), windows.CurrentProcess(), &thread, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return 0, fmt.Errorf("register console read thread: %w", err)
	}
	defer windows.CloseHandle(thread)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, io.EOF
	}
	done := make(chan struct{})
	c.readThread, c.readDone = thread, done
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.readThread = 0
		close(done)
		c.mu.Unlock()
	}()
	n, err := c.read(p)
	c.mu.Lock()
	closed = c.closed
	c.mu.Unlock()
	if closed {
		return 0, io.EOF
	}
	return n, err
}

// Close signals the cancel event, which ends an idle wait at once. If the read
// thread is inside ReadConsoleW, Close also repeats cancellation until the read
// completes: a single cancellation can report ERROR_NOT_FOUND in the interval
// just before the thread enters ReadConsoleW, and retrying closes that interval.
func (c *conInReader) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		done := c.readDone
		c.mu.Unlock()
		_ = windows.SetEvent(c.cancel)
		if done != nil {
		wait:
			for {
				c.mu.Lock()
				if c.readThread != 0 && c.nativeRead {
					procCancelSynchronousIo.Call(uintptr(c.readThread))
				}
				c.mu.Unlock()
				select {
				case <-done:
					break wait
				case <-time.After(time.Millisecond):
				}
			}
		}
		c.closeErr = windows.CloseHandle(c.h)
		_ = windows.CloseHandle(c.cancel)
	})
	return c.closeErr
}

// waitForText returns once ReadConsoleW would return text without blocking,
// or io.EOF when Close signals the cancel event. Records that yield no text
// (key releases, modifier presses, focus and buffer events) are discarded,
// as ReadConsoleW itself would discard them.
func (c *conInReader) waitForText() error {
	for {
		ready, err := c.discardUntilText()
		if err != nil || ready {
			return err
		}
		event, err := windows.WaitForMultipleObjects([]windows.Handle{c.h, c.cancel}, false, windows.INFINITE)
		if err != nil {
			return err
		}
		if event == windows.WAIT_OBJECT_0+1 {
			return io.EOF
		}
	}
}

func (c *conInReader) discardUntilText() (bool, error) {
	records := make([]inputRecord, 64)
	for {
		var total uint32
		if err := windows.GetNumberOfConsoleInputEvents(c.h, &total); err != nil {
			return false, err
		}
		if total == 0 {
			return false, nil
		}
		var peeked uint32
		r1, _, err := procPeekConsoleInputW.Call(uintptr(c.h), uintptr(unsafe.Pointer(&records[0])), uintptr(min(int(total), len(records))), uintptr(unsafe.Pointer(&peeked)))
		if r1 == 0 {
			return false, err
		}
		for i := uint32(0); i < peeked; i++ {
			if recordYieldsText(&records[i]) {
				return true, nil
			}
		}
		// Every peeked record is skipped by ReadConsoleW; remove exactly those.
		// Records that arrive meanwhile queue behind them and stay.
		var removed uint32
		r1, _, err = procReadConsoleInputW.Call(uintptr(c.h), uintptr(unsafe.Pointer(&records[0])), uintptr(peeked), uintptr(unsafe.Pointer(&removed)))
		if r1 == 0 {
			return false, err
		}
	}
}

// recordYieldsText reports whether ReadConsoleW returns text for the record:
// a key press with a character, or the character Windows attaches to the Alt
// release that completes an Alt+numpad sequence.
func recordYieldsText(record *inputRecord) bool {
	if record.EventType != keyEvent {
		return false
	}
	key := (*keyEventRecord)(unsafe.Pointer(&record.Event[0]))
	if key.UnicodeChar == 0 {
		return false
	}
	return key.KeyDown != 0 || key.VirtualKeyCode == windows.VK_MENU
}

func (c *conInReader) read(p []byte) (int, error) {
	if len(c.buf) == 0 && c.readErr != nil {
		return 0, c.readErr
	}
	if len(c.buf) == 0 && !c.suppressPasteSynthesis.Load() {
		// ReadConsoleW often does not relay the terminal's ESC[200~
		// brackets. When the console queue already looks paste-like,
		// drain that queue directly and synthesize bracketed paste
		// markers so KeyReader receives one PasteMsg.
		if c.pendingKeyCount() >= pasteEventThreshold {
			if synth := c.readPasteBatch(); len(synth) > 0 {
				c.buf = synth
			}
		}
	}
	for len(c.buf) == 0 {
		if err := c.waitForText(); err != nil {
			c.readErr = err
			return 0, err
		}
		var read uint32
		c.mu.Lock()
		c.nativeRead = true
		c.mu.Unlock()
		err := windows.ReadConsole(c.h, &c.wbuf[0], uint32(len(c.wbuf)), &read, nil)
		c.mu.Lock()
		c.nativeRead = false
		c.mu.Unlock()
		if err != nil {
			c.readErr = err
		}
		if read == 0 && c.readErr == nil {
			c.readErr = io.EOF
		}
		c.buf = []byte(c.textDecoder.decode(c.wbuf[:read], c.readErr != nil))
		if len(c.buf) == 0 && c.readErr != nil {
			return 0, c.readErr
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *conInReader) setPasteSynthesisEnabled(enabled bool) {
	c.suppressPasteSynthesis.Store(!enabled)
}

// pendingKeyCount returns the number of key-down events with
// printable/control characters currently queued. Native bracketed
// paste starters are treated as paste batches even before the normal
// heuristic threshold is reached, so a queued ESC[200~ opener does not
// fall back to the timing-sensitive ReadConsoleW byte path.
func (c *conInReader) pendingKeyCount() int {
	var total uint32
	if err := windows.GetNumberOfConsoleInputEvents(c.h, &total); err != nil || total == 0 {
		return 0
	}
	peekBuf := make([]inputRecord, min(int(total), 256))
	var read uint32
	r1, _, _ := procPeekConsoleInputW.Call(
		uintptr(c.h),
		uintptr(unsafe.Pointer(&peekBuf[0])),
		uintptr(len(peekBuf)),
		uintptr(unsafe.Pointer(&read)),
	)
	if r1 == 0 {
		return 0
	}
	var burst strings.Builder
	var prefix strings.Builder
	prefix.Grow(len(bracketedPasteStart))
	firstPrintable := true
	startsWithEsc := false
	for i := uint32(0); i < read; i++ {
		if peekBuf[i].EventType != keyEvent {
			continue
		}
		kr := (*keyEventRecord)(unsafe.Pointer(&peekBuf[i].Event[0]))
		if kr.KeyDown == 0 || kr.UnicodeChar == 0 {
			continue
		}
		if firstPrintable {
			startsWithEsc = kr.UnicodeChar == 0x1B
			firstPrintable = false
		}
		if prefix.Len() < len(bracketedPasteStart) {
			prefix.WriteRune(rune(kr.UnicodeChar))
			if prefix.String() == bracketedPasteStart {
				return pasteEventThreshold
			}
		}
		burst.WriteRune(rune(kr.UnicodeChar))
	}
	if total < uint32(pasteEventThreshold) {
		return 0
	}
	if startsWithEsc {
		return 0
	}
	return keysBeforeAnswer(burst.String())
}

// readPasteBatch drains pending console input and returns a bracketed
// paste sequence. Native ESC[200~ batches are passed through as-is;
// every other burst is wrapped once.
func (c *conInReader) readPasteBatch() []byte {
	recBuf := make([]inputRecord, 256)
	var units []uint16
	for {
		var n uint32
		if err := windows.GetNumberOfConsoleInputEvents(c.h, &n); err != nil || n == 0 {
			break
		}
		toRead := min(int(n), len(recBuf))
		var read uint32
		r1, _, _ := procReadConsoleInputW.Call(
			uintptr(c.h),
			uintptr(unsafe.Pointer(&recBuf[0])),
			uintptr(toRead),
			uintptr(unsafe.Pointer(&read)),
		)
		if r1 == 0 || read == 0 {
			break
		}
		for i := uint32(0); i < read; i++ {
			if recBuf[i].EventType != keyEvent {
				continue
			}
			kr := (*keyEventRecord)(unsafe.Pointer(&recBuf[i].Event[0]))
			if kr.KeyDown == 0 || kr.UnicodeChar == 0 {
				continue
			}
			ch := kr.UnicodeChar
			rep := kr.RepeatCount
			if rep == 0 {
				rep = 1
			}
			for j := uint16(0); j < rep; j++ {
				units = append(units, ch)
			}
		}
	}
	if len(units) == 0 {
		return nil
	}
	content := c.textDecoder.decode(units, false)
	if content == "" {
		return nil
	}
	return wrapPasteBatch(content)
}

func wrapPasteBatch(content string) []byte {
	if strings.Contains(content, bracketedPasteStart) || strings.Contains(content, bracketedPasteEnd) {
		return []byte(content)
	}
	return []byte(bracketedPasteStart + content + bracketedPasteEnd)
}

const keyEvent = 0x0001

type inputRecord struct {
	EventType uint16
	_         uint16
	// Union of event records; KEY_EVENT_RECORD is the largest we care
	// about. 16 bytes is enough to cover it on both 32- and 64-bit.
	Event [16]byte
}

type keyEventRecord struct {
	KeyDown         int32
	RepeatCount     uint16
	VirtualKeyCode  uint16
	VirtualScanCode uint16
	UnicodeChar     uint16
	ControlKeyState uint32
}

var (
	modKernel32             = windows.NewLazySystemDLL("kernel32.dll")
	procPeekConsoleInputW   = modKernel32.NewProc("PeekConsoleInputW")
	procReadConsoleInputW   = modKernel32.NewProc("ReadConsoleInputW")
	procCancelSynchronousIo = modKernel32.NewProc("CancelSynchronousIo")
)
