// Package termfilter filters a sandbox's terminal output before it
// reaches the user's terminal, dropping the escape sequences that act on
// the host.
//
// Most of what a program prints to a terminal stays in the terminal:
// cursor movement, colours, even a query whose answer goes back to the
// same program, which here means back into the sandbox. A few sequences
// reach further. OSC 52 reads or replaces the host clipboard, and VS
// Code's terminal honours it with no setting to turn it off, so any
// program in a sandbox could read a password you copied a minute ago.
// Others set the working directory the host terminal believes in (OSC 7),
// feed shell integration (OSC 133/633), post notifications, or tunnel a
// sequence through a terminal multiplexer to the terminal around it (DCS
// tmux;). See vscode-extension.plan.md, Phase 0, spike 2.
//
// So OSC sequences are allowlisted rather than blocklisted: window title,
// colours, hyperlinks to http/https, and progress pass; every other OSC,
// and every DCS, SOS, PM and APC string, is dropped whole. CSI and other
// sequences pass unchanged: their effects stay in the terminal, and a
// query's answer is typed into the sandbox's own input.
package termfilter

import (
	"bytes"
	"encoding/base64"
	"io"
	"strconv"
)

// maxOSC bounds how much of one OSC sequence is buffered. A longer one is
// dropped; nothing allowed needs more.
const maxOSC = 8 << 10

type state int

const (
	ground state = iota
	esc          // after ESC
	csi          // inside a control sequence, passed through
	osc          // inside an OSC, buffered
	oscEsc       // ESC inside an OSC: ST, or the OSC is aborted
	str          // inside a DCS/SOS/PM/APC string, dropped
	strEsc       // ESC inside a dropped string
	c2           // a 0xC2 lead byte, which may start a C1 control
)

// Writer filters what is written to it and passes the rest to W.
type Writer struct {
	w          io.Writer
	st         state
	prevC2     bool // the last byte inside an OSC or string was 0xC2
	intro      []byte
	payload    []byte
	overflow   bool
	out        bytes.Buffer
	DroppedOSC int // count of OSC sequences dropped, for tests and diagnostics

	// Notify, if set, is told of each notification the program asks the
	// terminal to post: a bell, OSC 9, 99 or 777, or an OSC 7501 status
	// record that says a program is blocked on the user. The OSC sequences are
	// still dropped from the output and the bell still passes; Notify only
	// lets agentctl pass the request on in a form it controls. Text is
	// exactly what the sandbox sent: the receiver must clean it.
	Notify func(Notice)
}

// Notice is one notification a program in the sandbox asked for.
type Notice struct {
	Kind string // "bell", "osc9", "osc99", "osc777" or "osc7501"
	Text string // the message, raw; empty for a bell
}

// New returns a Writer that filters into w.
func New(w io.Writer) *Writer {
	return &Writer{w: w}
}

// Write filters p. It always consumes all of p; a sequence cut off at the
// end is held until the next Write completes it.
func (f *Writer) Write(p []byte) (int, error) {
	f.out.Reset()
	for _, b := range p {
		f.step(b)
	}
	if f.out.Len() > 0 {
		if _, err := f.w.Write(f.out.Bytes()); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (f *Writer) step(b byte) {
	switch f.st {
	case ground:
		switch b {
		case 0x1b:
			f.st = esc
		case 0xc2:
			f.st = c2
		case 0x07:
			f.out.WriteByte(b)
			f.notify(Notice{Kind: "bell"})
		default:
			f.out.WriteByte(b)
		}

	case c2:
		// U+0080..U+009F: the 8-bit C1 controls, as a UTF-8 terminal
		// (xterm.js among them) decodes them.
		f.st = ground
		switch b {
		case 0x9d: // OSC
			f.startOSC([]byte{0xc2, 0x9d})
		case 0x90, 0x98, 0x9e, 0x9f: // DCS, SOS, PM, APC
			f.st, f.prevC2 = str, false
		case 0x9b: // CSI
			f.out.Write([]byte{0xc2, 0x9b})
			f.st = csi
		case 0x9c: // a stray ST
		case 0x1b:
			f.out.WriteByte(0xc2)
			f.st = esc
		case 0xc2:
			f.out.WriteByte(0xc2)
			f.st = c2
		default:
			f.out.Write([]byte{0xc2, b})
		}

	case esc:
		switch b {
		case '[':
			f.out.Write([]byte{0x1b, '['})
			f.st = csi
		case ']':
			f.startOSC([]byte{0x1b, ']'})
		case 'P', 'X', '^', '_':
			f.st, f.prevC2 = str, false
		case 0x1b:
			// ESC ESC: the first one is a lone ESC.
			f.out.WriteByte(0x1b)
		default:
			f.out.Write([]byte{0x1b, b})
			f.st = ground
		}

	case csi:
		switch {
		case b == 0x1b:
			f.st = esc
		case b == 0x18 || b == 0x1a: // CAN, SUB cancel it
			f.out.WriteByte(b)
			f.st = ground
		case b >= 0x40 && b <= 0x7e:
			f.out.WriteByte(b)
			f.st = ground
		default:
			f.out.WriteByte(b)
		}

	case osc:
		prevC2 := f.prevC2
		f.prevC2 = b == 0xc2
		switch {
		case b == 0x07: // BEL ends it
			f.endOSC([]byte{0x07})
		case b == 0x1b:
			f.st = oscEsc
		case b == 0x18 || b == 0x1a:
			f.dropOSC()
			f.st = ground
		case b == 0x9c && prevC2: // ST, U+009C
			if n := len(f.payload); n > 0 && !f.overflow {
				f.payload = f.payload[:n-1] // the C2 already buffered
			}
			f.endOSC([]byte{0xc2, 0x9c})
		default:
			f.payloadByte(b)
		}

	case oscEsc:
		if b == '\\' {
			f.endOSC([]byte{0x1b, '\\'})
			return
		}
		// Any other ESC aborts the OSC and starts a new sequence.
		f.dropOSC()
		f.st = esc
		f.step(b)

	case str:
		prevC2 := f.prevC2
		f.prevC2 = b == 0xc2
		switch {
		case b == 0x1b:
			f.st = strEsc
		case b == 0x18 || b == 0x1a:
			f.st = ground
		case b == 0x9c && prevC2: // ST, U+009C
			f.st = ground
		}

	case strEsc:
		if b == '\\' {
			f.st = ground
			return
		}
		f.st, f.prevC2 = str, b == 0xc2
		if b == 0x1b {
			f.st = strEsc
		}
	}
}

func (f *Writer) startOSC(intro []byte) {
	f.intro = append(f.intro[:0], intro...)
	f.payload = f.payload[:0]
	f.overflow = false
	f.prevC2 = false
	f.st = osc
}

func (f *Writer) payloadByte(b byte) {
	if f.overflow {
		return
	}
	if len(f.payload) >= maxOSC {
		f.overflow = true
		return
	}
	f.payload = append(f.payload, b)
}

func (f *Writer) dropOSC() {
	f.DroppedOSC++
	f.payload = f.payload[:0]
}

func (f *Writer) endOSC(term []byte) {
	f.st = ground
	if f.overflow || !allowedOSC(f.payload) {
		if !f.overflow {
			if n, ok := noticeOSC(f.payload); ok {
				f.notify(n)
			}
		}
		f.dropOSC()
		return
	}
	f.out.Write(f.intro)
	f.out.Write(f.payload)
	f.out.Write(term)
	f.payload = f.payload[:0]
}

// allowedOSC is the allowlist. payload is everything between the OSC
// introducer and its terminator.
func allowedOSC(payload []byte) bool {
	num, rest, _ := bytes.Cut(payload, []byte{';'})
	n, err := strconv.Atoi(string(num))
	if err != nil {
		return false
	}
	switch n {
	case 0, 1, 2: // icon name and window title
		return true
	case 4, 10, 11, 12, 104, 110, 111, 112: // colours; a query's answer goes to the sandbox
		return true
	case 8: // hyperlink: params;uri
		_, uri, ok := bytes.Cut(rest, []byte{';'})
		if !ok {
			return false
		}
		u := bytes.ToLower(uri)
		return len(u) == 0 || bytes.HasPrefix(u, []byte("http://")) || bytes.HasPrefix(u, []byte("https://"))
	case 9: // ConEmu progress (9;4;...) only; other 9;... are notifications
		return bytes.HasPrefix(rest, []byte("4;"))
	}
	return false
}

func (f *Writer) notify(n Notice) {
	if f.Notify != nil {
		f.Notify(n)
	}
}

// noticeOSC recognises the OSC sequences terminals turn into desktop
// notifications: 9;text (iTerm2, Windows Terminal; not 9;4; progress),
// 777;notify;title;body (urxvt, foot, Ghostty) and 99;metadata;text
// (kitty); and the OSC 7501 program-status records (Ghostty, Rex) whose
// state is "blocked": a program, or one of pi-subagents' runs, waiting
// for the user.
func noticeOSC(payload []byte) (Notice, bool) {
	num, rest, ok := bytes.Cut(payload, []byte{';'})
	if !ok {
		return Notice{}, false
	}
	switch string(num) {
	case "9":
		if bytes.HasPrefix(rest, []byte("4;")) {
			return Notice{}, false
		}
		return Notice{Kind: "osc9", Text: string(rest)}, true
	case "777":
		cmd, args, _ := bytes.Cut(rest, []byte{';'})
		if string(cmd) != "notify" {
			return Notice{}, false
		}
		title, body, _ := bytes.Cut(args, []byte{';'})
		text := string(title)
		if len(body) > 0 {
			if text != "" {
				text += ": "
			}
			text += string(body)
		}
		return Notice{Kind: "osc777", Text: text}, true
	case "7501":
		return statusNotice(rest)
	case "99":
		_, text, ok := bytes.Cut(rest, []byte{';'})
		if !ok {
			return Notice{}, false
		}
		return Notice{Kind: "osc99", Text: string(text)}, true
	}
	return Notice{}, false
}

// statusNotice reads an OSC 7501 record, key=value pairs separated by
// colons, with title and msg in base64:
// state=blocked:id=subagents/1a2b:app=pi-subagents:kind=question:title=...:msg=...
// Only a blocked record is a notice; the others report progress.
func statusNotice(rec []byte) (Notice, bool) {
	fields := map[string]string{}
	for _, pair := range bytes.Split(rec, []byte{':'}) {
		k, v, _ := bytes.Cut(pair, []byte{'='})
		fields[string(k)] = string(v)
	}
	if fields["state"] != "blocked" {
		return Notice{}, false
	}
	decode := func(s string) string {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return ""
		}
		return string(b)
	}
	title, msg := decode(fields["title"]), decode(fields["msg"])
	text := title
	if msg != "" {
		if text != "" {
			text += ": "
		}
		text += msg
	}
	if text == "" {
		text = "waiting for you"
	}
	return Notice{Kind: "osc7501", Text: text}, true
}
