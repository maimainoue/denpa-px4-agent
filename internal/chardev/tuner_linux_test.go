//go:build linux

package chardev

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/denpa-px4-agent/denpa-px4-agent/internal/backend"
)

func openForTest(t *testing.T, probe func(*os.File) error) (*Tuner, *os.File) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "px4video0")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tn := &Tuner{path: path, probe: probe, probeEvery: 5 * time.Millisecond}
	tn.mu.Lock()
	defer tn.mu.Unlock()
	if err := tn.ensureOpen(); err != nil {
		t.Fatal(err)
	}
	return tn, tn.f
}

func (t *Tuner) opened() *os.File {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.f
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal(what)
}

func TestTuner_選局していない間に抜かれたら閉じて_次は開き直せる(t *testing.T) {
	var gone atomic.Bool
	tn, f := openForTest(t, func(*os.File) error {
		if gone.Load() {
			return syscall.EIO
		}
		return syscall.ENOSYS
	})
	time.Sleep(50 * time.Millisecond)
	if tn.opened() != f {
		t.Fatal("つながっているのに閉じた")
	}
	gone.Store(true)
	waitFor(t, "抜かれても閉じない", func() bool { return tn.opened() == nil })
	if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("デバイスが開いたまま: %v", err)
	}

	gone.Store(false)
	tn.mu.Lock()
	err := tn.ensureOpen()
	tn.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if tn.opened() == nil {
		t.Error("挿し直して開いたデバイスを閉じた")
	}
	tn.Close()
}

func TestTuner_EIO以外の失敗では閉じない(t *testing.T) {
	for _, e := range []error{nil, syscall.ENOSYS, syscall.ENOTTY, syscall.EINTR} {
		tn, f := openForTest(t, func(*os.File) error { return e })
		if !tn.checkUnplug(f) || tn.opened() != f {
			t.Errorf("%v で閉じた", e)
		}
		tn.Close()
		if tn.checkUnplug(f) {
			t.Errorf("%v: 閉じたあとも見張っている", e)
		}
	}
}

func TestTuner_受信中に抜かれたら_読めたぶんを渡して閉じる(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	tn := &Tuner{f: r, streaming: true, hasCh: true, probe: func(*os.File) error { return syscall.EIO }}
	rd, err := tn.Start()
	if err != nil {
		t.Fatal(err)
	}
	want := []byte("残りの TS")
	w.Write(want)
	waitFor(t, "読み出しが始まらない", func() bool { return tn.lastRead.Load() != 0 })
	defer w.Close()
	if tn.checkUnplug(r) {
		t.Fatal("見張りが続いている")
	}
	got, err := io.ReadAll(rd)
	if !errors.Is(err, backend.ErrUnplugged) || string(got) != string(want) {
		t.Errorf("読めたのは %q (%v)", got, err)
	}
	tn.Stop() // 片付けは何度呼んでもよい
	if err := tn.Close(); err != nil {
		t.Error(err)
	}
	if _, err := tn.Start(); err == nil {
		t.Error("抜かれたのに読み出しを始められた")
	}
}
