package bolt

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aprksy/knitknot/pkg/ports/storage"
)

// Issue #93 regression: AddNodeFQNWithMeta inside a batch used to call
// db.Update directly and deadlock on the batch's writer lock.
func TestBatchAddNodeFQNWithMetaCompletes(t *testing.T) {
	s := openTest(t)
	done := make(chan error, 1)
	go func() {
		done <- s.Batch(func(tx storage.BatchTx) error {
			id, err := tx.AddNodeFQNWithMeta("svc", "org.svc", nil, "test", "")
			if err != nil {
				return err
			}
			other, err := tx.AddNode("svc", nil)
			if err != nil {
				return err
			}
			// FQN addressing must resolve nodes created in this batch.
			if err := tx.AddEdge("org.svc", other, "calls", nil); err != nil {
				return err
			}
			if n, ok := tx.GetNodeByFQN("org.svc"); !ok || n.ID != id {
				t.Errorf("GetNodeByFQN inside batch = %v, %v", n, ok)
			}
			if got := tx.GetEdgesFrom(id); len(got) != 1 {
				t.Errorf("edges inside batch = %d, want 1", len(got))
			}
			return nil
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Batch with AddNodeFQNWithMeta deadlocked")
	}
	if _, ok := s.GetNodeByFQN("org.svc"); !ok {
		t.Fatal("batch writes not visible after commit")
	}
}

// Issue #93: nested and concurrent batches are rejected, and Storage
// writes during an open batch fail clearly instead of joining it.
func TestBatchRejectsNestedConcurrentAndStorageWrites(t *testing.T) {
	s := openTest(t)
	err := s.Batch(func(tx storage.BatchTx) error {
		if _, err := tx.AddNode("a", nil); err != nil {
			return err
		}
		if err := s.Batch(func(storage.BatchTx) error { return nil }); !errors.Is(err, storage.ErrBatchInProgress) {
			t.Errorf("nested Batch err = %v, want ErrBatchInProgress", err)
		}
		if _, err := s.AddNode("b", nil); !errors.Is(err, storage.ErrBatchInProgress) {
			t.Errorf("Storage.AddNode during batch err = %v, want ErrBatchInProgress", err)
		}
		if _, err := s.AddNodeFQN("b", "org.b", nil); !errors.Is(err, storage.ErrBatchInProgress) {
			t.Errorf("Storage.AddNodeFQN during batch err = %v, want ErrBatchInProgress", err)
		}
		// Concurrent batch from another goroutine: rejected, not queued
		// into the open transaction.
		done := make(chan error, 1)
		go func() { done <- s.Batch(func(storage.BatchTx) error { return nil }) }()
		if err := <-done; !errors.Is(err, storage.ErrBatchInProgress) {
			t.Errorf("concurrent Batch err = %v, want ErrBatchInProgress", err)
		}
		// Storage reads still work and see the committed snapshot only.
		if got := len(s.GetAllNodes()); got != 0 {
			t.Errorf("Storage read during batch saw %d nodes, want committed snapshot (0)", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(s.GetAllNodes()); got != 1 {
		t.Fatalf("nodes after batch = %d, want 1", got)
	}
	// After the batch, single writes work again.
	if _, err := s.AddNode("c", nil); err != nil {
		t.Fatalf("AddNode after batch: %v", err)
	}
}

// Issue #93: concurrent use of the handle and concurrent Storage
// readers/writers around a batch must not race (run with -race).
func TestBatchConcurrentUse(t *testing.T) {
	s := openTest(t)
	var wg sync.WaitGroup
	err := s.Batch(func(tx storage.BatchTx) error {
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 50; j++ {
					_, _ = tx.AddNode("n", nil)
					_ = tx.GetAllNodes()
					_ = s.GetAllNodes() // committed snapshot read
					_, _ = s.AddNode("x", nil)
				}
			}()
		}
		wg.Wait()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(s.GetAllNodes()); got != 8*50 {
		t.Fatalf("nodes = %d, want %d (only batch writes landed)", got, 8*50)
	}
}

// A failing batch rolls back; the handle is dead afterwards.
func TestBatchRollbackAndDoneHandle(t *testing.T) {
	s := openTest(t)
	var leaked storage.BatchTx
	boom := errors.New("boom")
	err := s.Batch(func(tx storage.BatchTx) error {
		leaked = tx
		if _, err := tx.AddNode("a", nil); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Batch err = %v, want boom", err)
	}
	if got := len(s.GetAllNodes()); got != 0 {
		t.Fatalf("rolled-back batch left %d nodes", got)
	}
	if _, err := leaked.AddNode("b", nil); !errors.Is(err, storage.ErrBatchDone) {
		t.Fatalf("write via done handle err = %v, want ErrBatchDone", err)
	}
	if _, ok := leaked.GetNode("n1"); ok {
		t.Fatal("read via done handle reported a node")
	}
}
