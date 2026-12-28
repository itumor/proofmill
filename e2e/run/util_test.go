package run

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var (
	built    atomic.Bool // tree has made its folder
	stubbed  sync.Once
	stubErr  string
	cleanups []func()
	loading  sync.Mutex
	loaded   = map[string]bool{}
	folders  sync.Map // sandbox to its data folder
)

func random() string { b := make([]byte, 5); rand.Read(b); return hex.EncodeToString(b) }

func folder(s any) string { d, _ := folders.Load(s); return d.(string) }

// until polls another program, because there is no event to wait for.
func until(t testing.TB, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(90 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("waited too long")
		}
	}
}

func TestMain(m *testing.M) {
	os.Setenv("PROOFMILL_FAKE_SECRET", "must-stay-outside") // no sandbox may show it
	os.Setenv("PROOFMILL_FAKE_MODEL_KEY", fakeKey)
	code := m.Run()
	for _, f := range cleanups {
		f()
	}
	if built.Load() {
		dir, _ := tree()
		os.RemoveAll(dir)
	}
	os.Exit(code)
}

// atExit runs f after the last test, for things that all tests share.
func atExit(f func()) { cleanups = append(cleanups, f) }
