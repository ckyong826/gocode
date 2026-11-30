//go:build linux

package tool

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestFinishGroupWaitFailure(t *testing.T) {
	for _, tt := range []struct {
		name    string
		waitErr error
		killErr error
		signal  bool
	}{
		{"normal", nil, nil, true},
		{"already exited", nil, os.ErrProcessDone, true},
		{"wait failure", syscall.EINVAL, nil, true},
		{"signal failure", nil, syscall.EPERM, true},
		{"both fail", syscall.EINVAL, syscall.EPERM, true},
		{"no waitable child", syscall.ECHILD, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			err := finishGroup(tt.waitErr, func() error {
				called = true
				return tt.killErr
			})
			wantKill := tt.killErr
			if errors.Is(wantKill, os.ErrProcessDone) {
				wantKill = nil
			}
			if called != tt.signal || (err == nil) != (tt.waitErr == nil && wantKill == nil) ||
				(tt.waitErr != nil && !errors.Is(err, tt.waitErr)) ||
				(wantKill != nil && !errors.Is(err, wantKill)) {
				t.Fatalf("signalled=%v error=%v", called, err)
			}
		})
	}
}
