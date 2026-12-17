package cli

import (
	"testing"

	"github.com/apomonosi/sandboxing/internal/provider"
	"github.com/apomonosi/sandboxing/internal/review"
)

func TestSandboxMode(t *testing.T) {
	rev := provider.Mount{HostPath: "/p", GuestPath: review.MountPoint}
	scratch := provider.Mount{HostPath: "/s", GuestPath: "/s", Writable: true}
	cases := provider.Mount{HostPath: "/c", GuestPath: "/c"}
	for _, c := range []struct {
		mounts []provider.Mount
		want   string
	}{
		{nil, ModeIsolated},
		{[]provider.Mount{cases}, ModeIsolated},
		{[]provider.Mount{rev}, ModeReview},
		// A writable scratch folder beside the review mount: still review,
		// which is what the VS Code extension and changes commands go by.
		{[]provider.Mount{rev, scratch, cases}, ModeReview},
		{[]provider.Mount{scratch}, ModeLive},
	} {
		if got := sandboxMode(c.mounts); got != c.want {
			t.Errorf("sandboxMode(%v) = %s, want %s", c.mounts, got, c.want)
		}
	}
}
