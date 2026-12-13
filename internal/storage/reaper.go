package storage

import (
	"container/heap"
	"sync"
	"time"
)

type expiryItem struct {
	key   string
	at    time.Time
	index int  // position in the heap, -1 when not in it
	dead  bool // removed before (or after) being pushed
}

type expiryHeap []*expiryItem

func (h expiryHeap) Len() int           { return len(h) }
func (h expiryHeap) Less(i, j int) bool { return h[i].at.Before(h[j].at) }
func (h expiryHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *expiryHeap) Push(x any) {
	it := x.(*expiryItem)
	it.index = len(*h)
	*h = append(*h, it)
}
func (h *expiryHeap) Pop() any {
	old := *h
	n := len(old)
	it := old[n-1]
	old[n-1] = nil
	it.index = -1
	*h = old[:n-1]
	return it
}

// reaper sleeps until the earliest expiry and is woken early only when a new
// item becomes the earliest.
type reaper struct {
	mu     sync.Mutex
	items  expiryHeap
	wake   chan struct{}
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
	expire func(key string)
}

func newReaper(expire func(string)) *reaper {
	return &reaper{
		wake:   make(chan struct{}, 1),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
		expire: expire,
	}
}

func (r *reaper) add(it *expiryItem) {
	r.mu.Lock()
	first := false
	if !it.dead {
		heap.Push(&r.items, it)
		first = it.index == 0
	}
	r.mu.Unlock()
	if first {
		select {
		case r.wake <- struct{}{}:
		default: // a wake-up is already pending
		}
	}
}

func (r *reaper) remove(it *expiryItem) {
	r.mu.Lock()
	defer r.mu.Unlock()
	it.dead = true
	if it.index >= 0 {
		heap.Remove(&r.items, it.index)
	}
}

func (r *reaper) run() {
	defer close(r.done)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		var due []string
		var sleep <-chan time.Time // nil (blocks forever) when the heap is empty

		r.mu.Lock()
		now := time.Now()
		for len(r.items) > 0 && !now.Before(r.items[0].at) {
			due = append(due, heap.Pop(&r.items).(*expiryItem).key)
		}
		if len(r.items) > 0 {
			timer.Reset(r.items[0].at.Sub(now))
			sleep = timer.C
		}
		r.mu.Unlock()

		for _, key := range due {
			r.expire(key)
		}
		select {
		case <-sleep:
		case <-r.wake:
		case <-r.stop:
			return
		}
	}
}

func (r *reaper) close() {
	r.once.Do(func() { close(r.stop) })
	<-r.done
}
