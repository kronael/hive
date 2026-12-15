package job

import (
	"testing"
	"time"
)

func TestNameLocks(t *testing.T) {
	n := nameLocks{locks: map[string]*nameLock{}}
	unlockA := n.lock("a")
	unlockB := n.lock("b")
	acquired := make(chan struct{})
	go func() {
		n.lock("a")()
		close(acquired)
	}()
	select {
	case <-acquired:
		t.Fatal("second lock of a name was granted while the first was held")
	case <-time.After(50 * time.Millisecond):
	}
	unlockA()
	select {
	case <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("second lock of a name never granted after release")
	}
	unlockB()
	if len(n.locks) != 0 {
		t.Fatalf("locks left behind: %d", len(n.locks))
	}
}
