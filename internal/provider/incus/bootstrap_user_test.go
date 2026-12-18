package incus

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// These tests run bootstrap-user.sh for real, which adds and removes
// accounts on the machine running them. They therefore need root, a
// useradd, and an explicit opt-in; run them in a throwaway container:
//
//	AGENTCTL_TEST_BOOTSTRAP_USER=1 go test -run BootstrapUser ./internal/provider/incus/
func skipUnlessBootstrapUserTest(t *testing.T) {
	t.Helper()
	if os.Getenv("AGENTCTL_TEST_BOOTSTRAP_USER") != "1" {
		t.Skip("set AGENTCTL_TEST_BOOTSTRAP_USER=1 (as root, in a throwaway container) to run bootstrap-user.sh against this machine's accounts")
	}
	if os.Geteuid() != 0 {
		t.Skip("bootstrap-user.sh must run as root")
	}
	for _, tool := range []string{"sh", "useradd", "userdel", "sudo"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s on PATH", tool)
		}
	}
}

func runBootstrapUser(t *testing.T, username string) string {
	t.Helper()
	cmd := exec.Command("sh", "-s", "--", username)
	cmd.Stdin = strings.NewReader(bootstrapUserScript)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bootstrap-user.sh %s: %v\n%s", username, err, out)
	}
	uid, err := parseBootstrapUID(string(out))
	if err != nil {
		t.Fatal(err)
	}
	return uid
}

func addTestUser(t *testing.T, username string, args ...string) {
	t.Helper()
	t.Cleanup(func() {
		_ = exec.Command("userdel", "-r", username).Run()
		_ = os.Remove("/etc/sudoers.d/agentctl-" + username)
	})
	_ = exec.Command("userdel", "-r", username).Run()
	if out, err := exec.Command("useradd", append(args, username)...).CombinedOutput(); err != nil {
		t.Fatalf("useradd %s: %v\n%s", username, err, out)
	}
}

func assertUsableAccount(t *testing.T, username, uid string) {
	t.Helper()
	home := "/home/" + username
	fi, err := os.Stat(home)
	if err != nil {
		t.Fatalf("home directory: %v", err)
	}
	if !fi.IsDir() {
		t.Fatalf("%s is not a directory", home)
	}
	if got := strconv.FormatUint(uint64(fi.Sys().(*syscall.Stat_t).Uid), 10); got != uid {
		t.Errorf("%s owned by uid %s, want %s", home, got, uid)
	}
	if _, err := os.Stat("/etc/sudoers.d/agentctl-" + username); err != nil {
		t.Errorf("no sudoers rule: %v", err)
	}
	if out, err := exec.Command("su", "-", username, "-c", "sudo -n true").CombinedOutput(); err != nil {
		t.Errorf("%s has no passwordless sudo: %v\n%s", username, err, out)
	}
}

// An account that exists without its home directory, as in a sandbox where
// `agentctl create --agent=pi` failed with "Error: Command not found" (exit
// 127): the bootstrap used to report the uid and exit 0 without creating
// the home or the sudo rule.
func TestBootstrapUser_RepairsExistingUserWithoutHome(t *testing.T) {
	skipUnlessBootstrapUserTest(t)
	const name = "agentctl-t-nohome"
	addTestUser(t, name, "-M", "-d", "/home/"+name, "-s", "/bin/sh")
	if _, err := os.Stat("/home/" + name); !os.IsNotExist(err) {
		t.Fatalf("precondition: /home/%s should not exist (err=%v)", name, err)
	}

	uid := runBootstrapUser(t, name)
	assertUsableAccount(t, name, uid)

	// Idempotent: a second run keeps the home and what is in it.
	marker := "/home/" + name + "/.agentctl-marker"
	if err := os.WriteFile(marker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again := runBootstrapUser(t, name); again != uid {
		t.Errorf("second run reported uid %s, want %s", again, uid)
	}
	assertUsableAccount(t, name, uid)
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("second run lost a file in the home directory: %v", err)
	}
}

func TestBootstrapUser_CreatesNewUser(t *testing.T) {
	skipUnlessBootstrapUserTest(t)
	const name = "agentctl-t-new"
	t.Cleanup(func() {
		_ = exec.Command("userdel", "-r", name).Run()
		_ = os.Remove("/etc/sudoers.d/agentctl-" + name)
	})
	uid := runBootstrapUser(t, name)
	assertUsableAccount(t, name, uid)
}
