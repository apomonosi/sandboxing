package profile

import (
	"encoding/json"
	"os"
	"testing"
)

// TestLANCases runs the table the VS Code extension's own LAN-entry check
// is tested against (editors/vscode/src/test/fixtures/lan-cases.json),
// so the two can't disagree about which entries deny-LAN refuses.
func TestLANCases(t *testing.T) {
	data, err := os.ReadFile("../../editors/vscode/src/test/fixtures/lan-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Entry   string `json:"entry"`
		Refused bool   `json:"refused"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		rule, err := ParseAllowEntry(c.Entry)
		if err != nil {
			t.Errorf("%s: doesn't parse: %v", c.Entry, err)
			continue
		}
		_, err = CheckLANLiterals([]AllowRule{rule}, true)
		if got := err != nil; got != c.Refused {
			t.Errorf("%s: refused = %v (%v), table says %v", c.Entry, got, err, c.Refused)
		}
		if _, err := CheckLANLiterals([]AllowRule{rule}, false); err != nil {
			t.Errorf("%s: refused with the LAN open: %v", c.Entry, err)
		}
	}
}
