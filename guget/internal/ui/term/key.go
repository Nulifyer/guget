package term

import (
	"bufio"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// KeyKind is a coarse classification of a keypress.
type KeyKind int

const (
	KeyRune KeyKind = iota
	KeyEnter
	KeyTab
	KeyBackTab
	KeyBackspace
	KeyEsc
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyHome
	KeyEnd
	KeyPgUp
	KeyPgDn
	KeyDelete
	KeyF1
	KeyF2
	KeyF3
	KeyF4
	KeyF5
	KeyF6
	KeyF7
	KeyF8
	KeyF9
	KeyF10
	KeyF11
	KeyF12
)

// Key is a single decoded keypress. Ctrl is true for Ctrl+<rune> combos
// (Rune holds the lowercase letter; e.g. Ctrl+Q -> Rune='q', Ctrl=true).
// Alt is true for Alt+<rune> combos -- terminals encode these as
// ESC+<rune>, which we distinguish from bare Esc at decode time by
// peeking for a follow-up byte. Shift is set on arrow/home/end/pg keys
// when the terminal reports an xterm modifier of 2 or higher, so the
// editor can drive shift-select without needing its own shift latch.
type Key struct {
	Kind  KeyKind
	Rune  rune
	Ctrl  bool
	Alt   bool
	Shift bool
}

// KeyReader decodes bytes from a terminal into Key events. It owns its
// own buffered reader so escape sequences can be peeked.
type KeyReader struct {
	r           *bufio.Reader
	pasteSynth  pasteSynthesisController
	pendingPeek <-chan error
	// awaitsBackground is set until the terminal answered an OSC 11 query.
	// afterEsc is set when the last message was an Escape whose follow-up
	// did not come in time. cutOff is set when nothing came after the
	// answer's "ESC ]" in time: the rest may still come.
	awaitsBackground, afterEsc, cutOff bool
	// asked is when the terminal was asked.
	asked time.Time
	// queued are keys already read, for the next Reads.
	queued []InputMsg
}

// answerTime is how long after the question input can be the terminal's
// answer. Later on, all of it is keys.
const answerTime = 10 * time.Second

// AwaitBackground tells the reader that the terminal was asked for its
// background color, so that the answer is read as a BackgroundMsg and never
// as keys.
func (kr *KeyReader) AwaitBackground(asked bool) {
	kr.awaitsBackground, kr.asked = asked, time.Now()
}

func (kr *KeyReader) mayBeAnswer() bool {
	return kr.awaitsBackground && time.Since(kr.asked) < answerTime
}

// AwaitsBackground reports whether the answer has not come yet. Only the
// goroutine that calls Read may ask.
func (kr *KeyReader) AwaitsBackground() bool { return kr.awaitsBackground }

func NewKeyReader(r io.Reader) *KeyReader {
	kr := &KeyReader{r: bufio.NewReader(r)}
	if ps, ok := r.(pasteSynthesisController); ok {
		kr.pasteSynth = ps
	}
	return kr
}

const (
	bracketedPasteStart = "\x1b[200~"
	bracketedPasteEnd   = "\x1b[201~"
)

type pasteSynthesisController interface {
	setPasteSynthesisEnabled(enabled bool)
}

// Read blocks until the next input event is available. Returns one of
// Key, PasteMsg, MouseMsg, FocusMsg, BlurMsg depending on the CSI
// sequence the terminal emitted.
func (kr *KeyReader) Read() (InputMsg, error) {
	if len(kr.queued) > 0 {
		next := kr.queued[0]
		kr.queued = kr.queued[1:]
		return next, nil
	}
	if kr.pendingPeek != nil {
		err := <-kr.pendingPeek
		kr.pendingPeek = nil
		if err != nil {
			return nil, err
		}
	}
	b, err := kr.r.ReadByte()
	if err != nil {
		return nil, err
	}
	afterEsc := kr.afterEsc
	kr.afterEsc = false

	switch {
	case b == ']' && afterEsc && kr.mayBeAnswer():
		// A slow connection split the answer after its Escape.
		return kr.readBackground(Key{Kind: KeyRune, Rune: ']'})
	case b == '1' && kr.cutOff && kr.mayBeAnswer():
		// The rest of an answer cut off after its "ESC ]", or a typed 1.
		return kr.readAnswer("1", nil)
	case b == 0x1b:
		return kr.readEscape()
	case b == '\r' || b == '\n':
		return Key{Kind: KeyEnter}, nil
	case b == '\t':
		return Key{Kind: KeyTab}, nil
	case b == 0x7f:
		return Key{Kind: KeyBackspace}, nil
	case b == 0x08:
		// Most terminals (Windows Terminal, xterm) emit 0x08 for
		// Ctrl+Backspace and 0x7f for plain Backspace. Surface the
		// Ctrl modifier so the editor can do word-delete.
		return Key{Kind: KeyBackspace, Ctrl: true}, nil
	case b == 0x00:
		// 0x00 is historically both Ctrl+@ and Ctrl+Space. Decode
		// as Ctrl+Space -- far more useful as an editor shortcut.
		return Key{Kind: KeyRune, Rune: ' ', Ctrl: true}, nil
	case b >= 0x1c && b <= 0x1f:
		// ASCII control punctuation: Ctrl+\, ], ^ and _. Many terminals
		// emit the last of these for Ctrl+/ as well.
		return Key{Kind: KeyRune, Rune: rune(b + 0x40), Ctrl: true}, nil
	case b < 0x20:
		// Ctrl+<letter>: 0x01..0x1a maps to a..z
		return Key{Kind: KeyRune, Rune: rune(b - 1 + 'a'), Ctrl: true}, nil
	case b < 0x80:
		return Key{Kind: KeyRune, Rune: rune(b)}, nil
	}

	// UTF-8 multi-byte. Reconstruct.
	return kr.readUTF8(b)
}

func (kr *KeyReader) readUTF8(first byte) (InputMsg, error) {
	// Let bufio's standard decoder consume only the malformed prefix and retain
	// any valid following ASCII or escape byte for the next event.
	if err := kr.r.UnreadByte(); err != nil {
		return nil, err
	}
	r, _, err := kr.r.ReadRune()
	if err != nil {
		return nil, err
	}
	return Key{Kind: KeyRune, Rune: r}, nil
}

// readEscape handles ESC, ESC+[<...>, ESC+O<...>, and ESC+<rune> (Alt+rune)
// sequences. A bare ESC (no follow-up within a short window) returns KeyEsc.
func (kr *KeyReader) readEscape() (InputMsg, error) {
	// Peek with a wait so we can distinguish bare Esc from CSI. The
	// window needs to cover cold-buffer latency on ConPTY / SSH;
	// 8ms was too tight and caused arrow-key splits where the "["
	// arrived late, leaving "5~" or "~" remnants from PgUp/PgDn
	// sequences to leak in as literal runes. 50ms is well under
	// perceptible Esc lag and well over typical inter-byte delays.
	if !kr.peekAvailable(50 * time.Millisecond) {
		kr.afterEsc = true
		return Key{Kind: KeyEsc}, nil
	}
	b, err := kr.r.ReadByte()
	if err != nil {
		return Key{Kind: KeyEsc}, nil
	}
	switch b {
	case '[':
		return kr.readCSI()
	case ']':
		if kr.mayBeAnswer() {
			return kr.readBackground(Key{Kind: KeyRune, Rune: ']', Alt: true})
		}
	case 'O':
		// SS3: function keys on some terminals.
		c, err := kr.r.ReadByte()
		if err != nil {
			return Key{Kind: KeyEsc}, nil
		}
		switch c {
		case 'P', 'Q', 'R', 'S':
			return Key{Kind: KeyF1 + KeyKind(c-'P')}, nil
		case 'H':
			return Key{Kind: KeyHome}, nil
		case 'F':
			return Key{Kind: KeyEnd}, nil
		}
		return Key{Kind: KeyEsc}, nil
	}
	// Alt+<rune>: preserve the complete UTF-8 character after Escape.
	if b >= 0x20 && b < 0x7f {
		return Key{Kind: KeyRune, Rune: rune(b), Alt: true}, nil
	}
	if b >= 0x80 {
		msg, err := kr.readUTF8(b)
		if err != nil {
			return nil, err
		}
		k := msg.(Key)
		k.Alt = true
		return k, nil
	}
	return Key{Kind: KeyEsc}, nil
}

// readBackground reads the rest of an OSC 11 answer after its "ESC ]":
// "11;rgb:ffff/ffff/ffff" and BEL or ESC \. When something else follows,
// which stays unread, the user pressed typed.
func (kr *KeyReader) readBackground(typed Key) (InputMsg, error) {
	if !kr.peekAvailable(500 * time.Millisecond) {
		kr.cutOff = true
		return typed, nil
	}
	if b, err := kr.r.Peek(1); err != nil || b[0] != '1' {
		return typed, nil
	}
	return kr.readAnswer("", []InputMsg{typed})
}

// readAnswer reads an answer that starts with head to its end. Input that
// turns out not to be one is keys, after those in typed, and none is lost.
func (kr *KeyReader) readAnswer(head string, typed []InputMsg) (InputMsg, error) {
	const start, longest = "11;", 64
	kr.cutOff = false
	answer := []byte(head)
	typedInstead := func() (InputMsg, error) {
		kr.queued = typed
		for _, c := range answer {
			kr.queued = append(kr.queued, Key{Kind: KeyRune, Rune: rune(c)})
		}
		return kr.Read()
	}
	for {
		if len(answer) > 0 && len(answer) < len(start) && !kr.peekAvailable(500*time.Millisecond) {
			return typedInstead() // a 1 or two, and nothing more
		}
		next, err := kr.r.Peek(1)
		if err != nil {
			return nil, err
		}
		b := next[0]
		if len(answer) >= len(start) && (b == 0x07 || b == 0x1b) {
			break
		}
		if len(answer) < len(start) && b != start[len(answer)] || len(answer) >= len(start) && !strings.ContainsRune("0123456789abcdefABCDEFrg:/?", rune(b)) || len(answer) >= longest {
			return typedInstead()
		}
		answer = append(answer, b)
		_, _ = kr.r.ReadByte()
	}
	if end, _ := kr.r.ReadByte(); end == 0x1b {
		if b, err := kr.r.ReadByte(); err != nil {
			return nil, err
		} else if b != '\\' {
			_ = kr.r.UnreadByte()
		}
	}
	kr.awaitsBackground = false
	if color, ok := parseBackground(strings.TrimPrefix(string(answer), start)); ok {
		return color, nil
	}
	return FocusMsg{}, nil // an answer without a color: nothing to act on
}

// keysBeforeAnswer is how many keys of a burst of input came before the
// terminal's OSC 11 answer in it, or all of them without one. The answer
// arrives as many keys at once, as a paste does, and is not one.
func keysBeforeAnswer(burst string) int {
	keys, _, _ := strings.Cut(burst, "\x1b]11;")
	return utf8.RuneCountInString(keys)
}

// parseBackground reads an X color, rgb:RR/GG/BB with one to four hex digits
// each, or rgba: with a fourth part.
func parseBackground(s string) (BackgroundMsg, bool) {
	_, parts, ok := strings.Cut(s, ":")
	values := strings.Split(parts, "/")
	if !ok || len(values) < 3 {
		return BackgroundMsg{}, false
	}
	var rgb [3]float64
	for i := range rgb {
		n, err := strconv.ParseUint(values[i], 16, 16)
		if err != nil {
			return BackgroundMsg{}, false
		}
		rgb[i] = float64(n) / float64(uint64(1)<<(4*len(values[i]))-1)
	}
	return BackgroundMsg{rgb[0], rgb[1], rgb[2]}, true
}

func (kr *KeyReader) readCSI() (InputMsg, error) {
	// CSI: read until a final byte in 0x40..0x7e.
	//
	// SGR mouse (CSI <...M|m) has a '<' intermediate byte we need to
	// detect early so decodeCSI doesn't mis-parse the params. Legacy
	// X10 mouse (CSI M<b><x><y>) is a fixed 3-byte payload right after
	// the M with no semicolons -- handled via the sgr=false path.
	var params []byte
	sgrMouse := false
	for {
		b, err := kr.r.ReadByte()
		if err != nil {
			return nil, err
		}
		// SGR mouse introducer: remember it and drop from params so
		// the numeric parser doesn't trip on the '<'.
		if len(params) == 0 && b == '<' {
			sgrMouse = true
			continue
		}
		// Legacy X10 mouse: CSI M <btn> <x> <y>. The M arrives as a
		// terminator (0x40-0x7e), so we branch here before the final-
		// byte check swallows it.
		if len(params) == 0 && !sgrMouse && b == 'M' {
			return kr.readLegacyMouse()
		}
		if b >= 0x40 && b <= 0x7e {
			if sgrMouse && (b == 'M' || b == 'm') {
				return decodeSGRMouse(params, b == 'M')
			}
			// Bracketed paste start: CSI 200~ -> collect until 201~.
			if b == '~' && string(params) == "200" {
				return kr.readPaste()
			}
			// Focus in/out: CSI I / CSI O (no params).
			if len(params) == 0 && b == 'I' {
				return FocusMsg{}, nil
			}
			if len(params) == 0 && b == 'O' {
				return BlurMsg{}, nil
			}
			return decodeCSI(params, b), nil
		}
		params = append(params, b)
	}
}

// readPaste accumulates bytes until CSI 201~ (paste end) and returns
// them as a single PasteMsg. Most CSI/escape bytes inside the paste are
// passed through verbatim; nested bracketed-paste controls are stripped
// because they are terminal framing, not editor text.
func (kr *KeyReader) readPaste() (InputMsg, error) {
	if kr.pasteSynth != nil {
		kr.pasteSynth.setPasteSynthesisEnabled(false)
		defer kr.pasteSynth.setPasteSynthesisEnabled(true)
	}
	var buf []byte
	const endSeq = bracketedPasteEnd
	for {
		b, err := kr.r.ReadByte()
		if err != nil {
			return nil, err
		}
		buf = append(buf, b)
		// Fast path: check the tail of buf for the terminator.
		if len(buf) >= len(endSeq) && string(buf[len(buf)-len(endSeq):]) == endSeq {
			buf = buf[:len(buf)-len(endSeq)]
			return PasteMsg{Text: cleanPasteText(string(buf))}, nil
		}
		// Safety cap: 16 MB. A paste longer than that is almost
		// certainly a wedged terminal; drop the partial, drain through
		// the closing marker, and return an empty PasteMsg. Draining is
		// important: otherwise the unread tail is parsed as ordinary
		// keys and paste control bytes leak into editor input.
		if len(buf) > 16*1024*1024 {
			if err := kr.discardPasteUntilEnd(buf, endSeq); err != nil {
				return nil, err
			}
			return PasteMsg{}, nil
		}
	}
}

func cleanPasteText(s string) string {
	if !strings.Contains(s, "\x1b[") {
		return s
	}
	s = strings.ReplaceAll(s, bracketedPasteStart, "")
	s = strings.ReplaceAll(s, bracketedPasteEnd, "")
	return s
}

func (kr *KeyReader) discardPasteUntilEnd(buf []byte, endSeq string) error {
	window := append([]byte(nil), buf...)
	if keep := len(endSeq) - 1; len(window) > keep {
		window = window[len(window)-keep:]
	}
	for {
		b, err := kr.r.ReadByte()
		if err != nil {
			return err
		}
		window = append(window, b)
		if len(window) > len(endSeq) {
			window = window[len(window)-len(endSeq):]
		}
		if len(window) == len(endSeq) && string(window) == endSeq {
			return nil
		}
	}
}

// readLegacyMouse decodes the X10 encoding: three bytes after "CSI M",
// biased by 32. It's obsolete but still emitted by some terminals when
// SGR isn't negotiated. Coordinates are 1-based in both encodings.
func (kr *KeyReader) readLegacyMouse() (InputMsg, error) {
	buf := make([]byte, 3)
	if _, err := io.ReadFull(kr.r, buf); err != nil {
		return nil, err
	}
	code := int(buf[0]) - 32
	x := int(buf[1]) - 32
	y := int(buf[2]) - 32
	return mouseFromCode(code, x, y, true), nil
}

// decodeSGRMouse parses "CSI <code;x;y M|m" into a MouseMsg. The final
// byte tells us press vs release: capital M = press, lowercase m =
// release. Motion events show up with the motion bit (32) set in code.
func decodeSGRMouse(params []byte, press bool) (InputMsg, error) {
	// Three ';'-separated integers.
	code, x, y, ok := parseThreeInts(params)
	if !ok {
		return Key{Kind: KeyEsc}, nil
	}
	return mouseFromCode(code, x, y, press), nil
}

// mouseFromCode extracts button / action / modifiers from an xterm
// mouse code. Bit layout: 0-1 = button low bits, 2 = shift, 3 = alt,
// 4 = ctrl, 5 = motion flag, 6+7 = button high bits (wheel & extended).
func mouseFromCode(code, x, y int, press bool) MouseMsg {
	shift := code&4 != 0
	alt := code&8 != 0
	ctrl := code&16 != 0
	motion := code&32 != 0
	btnLow := code & 3
	btnHigh := code >> 6 // 0, 1 (wheel), 2 (extended)

	var btn MouseButton
	var act MouseAction
	switch btnHigh {
	case 1:
		// Wheel: low bits 0=up, 1=down, 2=left (tilt), 3=right (tilt).
		switch btnLow {
		case 0:
			btn = MouseButtonWheelUp
		case 1:
			btn = MouseButtonWheelDown
		case 2:
			btn = MouseButtonWheelLeft
		case 3:
			btn = MouseButtonWheelRight
		}
		act = MouseActionPress
	default:
		switch btnLow {
		case 0:
			btn = MouseButtonLeft
		case 1:
			btn = MouseButtonMiddle
		case 2:
			btn = MouseButtonRight
		case 3:
			// 3 in SGR = release of whichever button. Legacy X10
			// reports all releases as 3 (no which-button info).
			btn = MouseButtonNone
		}
		if motion {
			act = MouseActionMotion
		} else if !press || btnLow == 3 {
			act = MouseActionRelease
		} else {
			act = MouseActionPress
		}
	}
	return MouseMsg{X: x, Y: y, Button: btn, Action: act, Shift: shift, Alt: alt, Ctrl: ctrl}
}

// parseThreeInts splits params on ';' and parses three decimals. Used
// only by SGR mouse decoding; returns ok=false on malformed input.
func parseThreeInts(params []byte) (a, b, c int, ok bool) {
	vals := [3]int{}
	idx := 0
	cur := 0
	started := false
	for _, ch := range params {
		if ch == ';' {
			if !started || idx >= 2 {
				if idx >= 3 {
					return 0, 0, 0, false
				}
			}
			vals[idx] = cur
			idx++
			cur = 0
			started = false
			if idx >= 3 {
				return 0, 0, 0, false
			}
			continue
		}
		if ch < '0' || ch > '9' {
			return 0, 0, 0, false
		}
		cur = cur*10 + int(ch-'0')
		started = true
	}
	if !started || idx != 2 {
		return 0, 0, 0, false
	}
	vals[2] = cur
	return vals[0], vals[1], vals[2], true
}

func decodeCSI(params []byte, final byte) Key {
	// xterm modifier encoding: two params "<code>;<mod>" for arrow/
	// home/end keys, and "<n>;<mod>" for tilde codes. mod = 1 + bits
	// where bit 0 = Shift, bit 1 = Alt, bit 2 = Ctrl. No mod param
	// means unmodified.
	p1, p2 := splitCSIParams(params)
	mod := parseModifier(p2)
	apply := func(k Key) Key {
		if mod.Shift {
			k.Shift = true
		}
		if mod.Alt {
			k.Alt = true
		}
		if mod.Ctrl {
			k.Ctrl = true
		}
		return k
	}
	switch final {
	case 'P', 'Q', 'R', 'S':
		return apply(Key{Kind: KeyF1 + KeyKind(final-'P')})
	case 'A':
		return apply(Key{Kind: KeyUp})
	case 'B':
		return apply(Key{Kind: KeyDown})
	case 'C':
		return apply(Key{Kind: KeyRight})
	case 'D':
		return apply(Key{Kind: KeyLeft})
	case 'H':
		return apply(Key{Kind: KeyHome})
	case 'F':
		return apply(Key{Kind: KeyEnd})
	case 'Z':
		return Key{Kind: KeyBackTab}
	case '~':
		switch p1 {
		case "11", "12", "13", "14":
			return apply(Key{Kind: KeyF1 + KeyKind(p1[1]-'1')})
		case "1":
			return apply(Key{Kind: KeyHome})
		case "3":
			return apply(Key{Kind: KeyDelete})
		case "4":
			return apply(Key{Kind: KeyEnd})
		case "5":
			return apply(Key{Kind: KeyPgUp})
		case "6":
			return apply(Key{Kind: KeyPgDn})
		case "15":
			return Key{Kind: KeyF5}
		case "17":
			return Key{Kind: KeyF6}
		case "18":
			return Key{Kind: KeyF7}
		case "19":
			return Key{Kind: KeyF8}
		case "20":
			return Key{Kind: KeyF9}
		case "21":
			return Key{Kind: KeyF10}
		case "23":
			return Key{Kind: KeyF11}
		case "24":
			return Key{Kind: KeyF12}
		}
	}
	return Key{Kind: KeyEsc}
}

// splitCSIParams divides a CSI param byte string at the first ';' and
// returns the two halves as strings. Extra params beyond the second
// are ignored -- none of the sequences we care about use them.
func splitCSIParams(params []byte) (string, string) {
	for i, b := range params {
		if b == ';' {
			return string(params[:i]), string(params[i+1:])
		}
	}
	return string(params), ""
}

// csiModifier carries the decoded modifier bits from an xterm-style
// keypress param. Unknown / missing params decode to zero value.
type csiModifier struct {
	Shift bool
	Alt   bool
	Ctrl  bool
}

// parseModifier turns a CSI modifier param ("2", "5", etc) into a
// csiModifier. Per xterm, the value is 1 + bitmask of Shift(1) /
// Alt(2) / Ctrl(4). An empty or unparseable string yields no modifiers.
func parseModifier(s string) csiModifier {
	if s == "" {
		return csiModifier{}
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return csiModifier{}
		}
		n = n*10 + int(c-'0')
	}
	if n < 1 {
		return csiModifier{}
	}
	bits := n - 1
	return csiModifier{
		Shift: bits&1 != 0,
		Alt:   bits&2 != 0,
		Ctrl:  bits&4 != 0,
	}
}

// peekAvailable has at most one outstanding read. After an Escape timeout,
// the next Read joins that pending peek before accessing bufio again. This
// preserves read fragments without concurrent reader access or discarded bytes.
func (kr *KeyReader) peekAvailable(d time.Duration) bool {
	if kr.r.Buffered() > 0 {
		return true
	}
	done := make(chan error, 1)
	kr.pendingPeek = done
	go func() { _, err := kr.r.Peek(1); done <- err }()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case err := <-done:
		kr.pendingPeek = nil
		return err == nil
	case <-timer.C:
		return false
	}
}
