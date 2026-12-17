package termfilter

import (
	"bytes"
	"strings"
	"testing"
)

func filter(in string) string {
	var b bytes.Buffer
	New(&b).Write([]byte(in))
	return b.String()
}

// filterBytewise feeds the input one byte per Write, which must give the
// same result: sequences arrive split across reads all the time.
func filterBytewise(in string) string {
	var b bytes.Buffer
	f := New(&b)
	for i := 0; i < len(in); i++ {
		f.Write([]byte{in[i]})
	}
	return b.String()
}

const (
	ESC  = "\x1b"
	BEL  = "\x07"
	ST   = ESC + `\`
	OSC8 = "\xc2\x9d" // U+009D
	ST8  = "\xc2\x9c" // U+009C
)

func TestFilter(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"plain text and UTF-8", "héllo © wörld\r\n", "héllo © wörld\r\n"},
		{"colours pass", ESC + "[1;31mred" + ESC + "[0m", ESC + "[1;31mred" + ESC + "[0m"},
		{"cursor and screen pass", ESC + "[2J" + ESC + "[H" + ESC + "7" + ESC + "8", ESC + "[2J" + ESC + "[H" + ESC + "7" + ESC + "8"},
		{"title passes (BEL)", ESC + "]0;my title" + BEL + "x", ESC + "]0;my title" + BEL + "x"},
		{"title passes (ST)", ESC + "]2;t" + ST, ESC + "]2;t" + ST},
		{"https hyperlink passes", ESC + "]8;;https://example.com" + ST + "link" + ESC + "]8;;" + ST, ESC + "]8;;https://example.com" + ST + "link" + ESC + "]8;;" + ST},
		{"progress passes", ESC + "]9;4;1;50" + BEL, ESC + "]9;4;1;50" + BEL},
		{"colour query passes", ESC + "]11;?" + BEL, ESC + "]11;?" + BEL},

		{"clipboard read dropped", "a" + ESC + "]52;c;?" + BEL + "b", "ab"},
		{"clipboard write dropped", ESC + "]52;c;aGVsbG8=" + ST + "z", "z"},
		{"clipboard via 8-bit OSC dropped", "a" + OSC8 + "52;c;?" + ST8 + "b", "ab"},
		{"clipboard via 8-bit OSC, 7-bit ST", OSC8 + "52;c;?" + BEL + "b", "b"},
		{"cwd report dropped", ESC + "]7;file:///etc" + BEL, ""},
		{"shell integration dropped", ESC + "]633;E;rm -rf ~;nonce" + BEL + ESC + "]133;A" + BEL, ""},
		{"notification dropped", ESC + "]777;notify;hi;there" + BEL + ESC + "]9;hello" + BEL, ""},
		{"iTerm2 dropped", ESC + "]1337;File=inline=1:AAAA" + BEL, ""},
		{"vscode: hyperlink dropped", ESC + "]8;;vscode://vscode.git/clone?url=x" + ST + "t" + ESC + "]8;;" + ST, "t" + ESC + "]8;;" + ST},
		{"file: hyperlink dropped", ESC + "]8;;file:///etc/passwd" + BEL + "t", "t"},
		{"non-numeric OSC dropped", ESC + "]L;x" + BEL, ""},
		{"DCS dropped", "a" + ESC + "Ptmux;" + ESC + ESC + "]52;c;?" + BEL + ST + "b", "ab"},
		{"8-bit DCS dropped", "a\xc2\x90q#0;2;0;0;0" + ST8 + "b", "ab"},
		{"APC dropped", ESC + "_Gf=100;AAAA" + ST + "x", "x"},
		{"SOS and PM dropped", ESC + "Xsos" + ST + ESC + "^pm" + ST + "y", "y"},
		{"OSC aborted by ESC, next sequence parsed", ESC + "]52;c;?" + ESC + "[1mB", ESC + "[1mB"},
		{"OSC cancelled by CAN", ESC + "]52;c;?\x18rest", "rest"},
		{"unterminated OSC withheld", "x" + ESC + "]52;c;?", "x"},
		{"8-bit CSI passes", "\xc2\x9b1m", "\xc2\x9b1m"},
		{"stray 8-bit ST dropped", "a" + ST8 + "b", "ab"},
		{"C2 before ESC", "\xc2" + ESC + "[1m", "\xc2" + ESC + "[1m"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := filter(tt.in); got != tt.want {
				t.Errorf("filter(%q) = %q, want %q", tt.in, got, tt.want)
			}
			if got := filterBytewise(tt.in); got != tt.want {
				t.Errorf("bytewise filter(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// A continuation byte 0x9C inside a dropped string isn't ST unless it
// follows 0xC2: "Ŝ" is C5 9C.
func TestFilter_ContinuationByteIsNotST(t *testing.T) {
	in := ESC + "Pdata Ŝ more" + ST + "after"
	if got := filter(in); got != "after" {
		t.Errorf("filter() = %q, want only the text after the DCS", got)
	}
}

func TestFilter_LongOSCDropped(t *testing.T) {
	in := ESC + "]0;" + strings.Repeat("x", maxOSC+10) + BEL + "end"
	if got := filter(in); got != "end" {
		t.Errorf("filter(long title) = %q..., want it dropped", truncate(got))
	}
	// And the overflowed OSC still ends on an 8-bit ST.
	in = OSC8 + "0;" + strings.Repeat("x", maxOSC+10) + ST8 + "end"
	if got := filter(in); got != "end" {
		t.Errorf("filter(long 8-bit title) = %q..., want it dropped", truncate(got))
	}
}

func truncate(s string) string {
	if len(s) > 40 {
		return s[:40]
	}
	return s
}

// checkClean is the property the filter exists for: whatever goes in,
// no OSC other than allowed ones, and no DCS/SOS/PM/APC introducer, comes
// out. It parses the output independently of the filter's own code.
func checkClean(t *testing.T, out []byte) {
	t.Helper()
	for i := 0; i < len(out); i++ {
		var rest []byte
		switch {
		case out[i] == 0x1b && i+1 < len(out) && (out[i+1] == 'P' || out[i+1] == 'X' || out[i+1] == '^' || out[i+1] == '_'):
			t.Fatalf("output has a string introducer ESC %c at %d: %q", out[i+1], i, out)
		case out[i] == 0xc2 && i+1 < len(out) && (out[i+1] == 0x90 || out[i+1] == 0x98 || out[i+1] == 0x9e || out[i+1] == 0x9f):
			t.Fatalf("output has an 8-bit string introducer at %d: %q", i, out)
		case out[i] == 0x1b && i+1 < len(out) && out[i+1] == ']':
			rest = out[i+2:]
		case out[i] == 0xc2 && i+1 < len(out) && out[i+1] == 0x9d:
			rest = out[i+2:]
		default:
			continue
		}
		end := len(rest)
		for j, b := range rest {
			if b == 0x07 || b == 0x1b || b == 0x18 || b == 0x1a || (b == 0x9c && j > 0 && rest[j-1] == 0xc2) {
				end = j
				if b == 0x9c {
					end = j - 1
				}
				break
			}
		}
		if !allowedOSC(rest[:end]) {
			t.Fatalf("output has a disallowed OSC %q: %q", rest[:end], out)
		}
	}
}

func FuzzFilter(f *testing.F) {
	for _, s := range []string{
		ESC + "]52;c;?" + BEL, OSC8 + "52;c;?" + ST8, ESC + "Ptmux;" + ESC + ESC + "]52;c;?" + BEL + ST,
		ESC + "]0;ok" + BEL, ESC + "]8;;https://x" + ST, "\xc2\xc2\x9d52;c;?\x07", ESC + ESC + "]52;;" + BEL,
		ESC + "]0;a" + ESC + "]52;c;?" + BEL,
	} {
		f.Add([]byte(s), uint8(3))
	}
	f.Fuzz(func(t *testing.T, in []byte, chunk uint8) {
		var whole, split bytes.Buffer
		New(&whole).Write(in)
		checkClean(t, whole.Bytes())

		n := int(chunk%16) + 1
		w := New(&split)
		for i := 0; i < len(in); i += n {
			end := i + n
			if end > len(in) {
				end = len(in)
			}
			w.Write(in[i:end])
		}
		if !bytes.Equal(whole.Bytes(), split.Bytes()) {
			t.Fatalf("split writes changed the output:\n whole %q\n split %q", whole.Bytes(), split.Bytes())
		}
	})
}

func TestFilter_Notify(t *testing.T) {
	tests := []struct {
		name, in, out string
		want          []Notice
	}{
		{"bell passes and is reported", "a" + BEL + "b", "a" + BEL + "b", []Notice{{Kind: "bell"}}},
		{"BEL ending an OSC is no bell", ESC + "]0;title" + BEL, ESC + "]0;title" + BEL, nil},
		{"OSC 9", ESC + "]9;Claude needs your permission" + BEL, "", []Notice{{"osc9", "Claude needs your permission"}}},
		{"OSC 9 with ST", ESC + "]9;done" + ST, "", []Notice{{"osc9", "done"}}},
		{"OSC 9 progress is no notice", ESC + "]9;4;1;50" + BEL, ESC + "]9;4;1;50" + BEL, nil},
		{"OSC 777", ESC + "]777;notify;pi;waiting for input" + ST, "", []Notice{{"osc777", "pi: waiting for input"}}},
		{"OSC 777 other", ESC + "]777;preexec" + ST, "", nil},
		{"OSC 99", ESC + "]99;i=1:d=0;Task finished" + ST, "", []Notice{{"osc99", "Task finished"}}},
		{"C1 OSC 9", OSC8 + "9;hi" + ST8, "", []Notice{{"osc9", "hi"}}},
		{"OSC 7501 blocked", ESC + "]7501;state=blocked:id=subagents/1a2b:app=pi-subagents:kind=question:title=d29ya2Vy:msg=V2FpdGluZyBmb3IgYSByZXBseQ==" + ST, "", []Notice{{"osc7501", "worker: Waiting for a reply"}}},
		{"OSC 7501 working is no notice", ESC + "]7501;state=working:id=subagents/1a2b:app=pi-subagents:title=d29ya2Vy:msg=UnVubmluZw==" + ST, "", nil},
		{"OSC 7501 clear is no notice", ESC + "]7501;state=clear:id=subagents/1a2b" + ST, "", nil},
		{"clipboard is no notice", ESC + "]52;c;aGk=" + BEL, "", nil},
	}
	for _, tt := range tests {
		for _, bytewise := range []bool{false, true} {
			var b bytes.Buffer
			var got []Notice
			f := New(&b)
			f.Notify = func(n Notice) { got = append(got, n) }
			if bytewise {
				for i := 0; i < len(tt.in); i++ {
					f.Write([]byte{tt.in[i]})
				}
			} else {
				f.Write([]byte(tt.in))
			}
			if b.String() != tt.out {
				t.Errorf("%s (bytewise %v): output %q, want %q", tt.name, bytewise, b.String(), tt.out)
			}
			if len(got) != len(tt.want) {
				t.Errorf("%s (bytewise %v): notices %q, want %q", tt.name, bytewise, got, tt.want)
				continue
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("%s (bytewise %v): notice %q, want %q", tt.name, bytewise, got[i], tt.want[i])
				}
			}
		}
	}
}
