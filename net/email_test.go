package net

import (
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"gopkg.in/gomail.v2"
)

type fakeSender struct {
	mu      sync.Mutex
	batches [][]string
	err     error
	block   chan struct{} // first call waits on this channel when set
	entered chan struct{} // closed when the blocked call starts
	done    chan struct{} // closed when the blocked call returns
}

func (f *fakeSender) send(msgs ...*gomail.Message) error {
	f.mu.Lock()
	first := f.block != nil && f.entered != nil
	if first {
		close(f.entered)
		f.entered = nil
	}
	err := f.err
	f.mu.Unlock()

	if first {
		<-f.block
		defer close(f.done)
	}

	subjects := []string{}
	for _, m := range msgs {
		subjects = append(subjects, m.GetHeader("Subject")...)
	}
	f.mu.Lock()
	f.batches = append(f.batches, subjects)
	f.mu.Unlock()
	return err
}

func (f *fakeSender) snapshot() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.batches...)
}

func TestSMTPSendConcurrent(t *testing.T) {
	t.Setenv("TESTING", "")
	f := &fakeSender{}
	s := &SMTP{send: f.send}

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs <- s.Send(Email{Subject: fmt.Sprintf("s%d", i), To: []string{"a@b.com"}, TextBody: "x"})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		assert.NoError(t, err)
	}

	batches := f.snapshot()
	assert.Len(t, batches, 16)
	seen := map[string]int{}
	for _, b := range batches {
		assert.Len(t, b, 1)
		for _, subj := range b {
			seen[subj]++
		}
	}
	assert.Len(t, seen, 16)
	for subj, n := range seen {
		assert.Equal(t, 1, n, subj)
	}
	assert.Empty(t, s.EmailQueue)
}

func TestSMTPSendTimeoutIsolated(t *testing.T) {
	t.Setenv("TESTING", "")
	f := &fakeSender{
		block:   make(chan struct{}),
		entered: make(chan struct{}),
		done:    make(chan struct{}),
	}
	entered := f.entered
	s := &SMTP{send: f.send, timeout: 50 * time.Millisecond}

	err := s.Send(Email{Subject: "late", To: []string{"a@b.com"}, TextBody: "x"})
	assert.Error(t, err)
	<-entered

	assert.NoError(t, s.Send(Email{Subject: "next", To: []string{"a@b.com"}, TextBody: "x"}))
	close(f.block)
	<-f.done

	assert.Equal(t, [][]string{{"next"}, {"late"}}, f.snapshot())
}

func TestSMTPQueueEmailConcurrent(t *testing.T) {
	t.Setenv("TESTING", "")
	f := &fakeSender{}
	s := &SMTP{send: f.send}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			assert.NoError(t, s.QueueEmail(Email{Subject: fmt.Sprintf("q%d", i), To: []string{"a@b.com"}, TextBody: "x"}))
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		assert.NoError(t, s.SendQueue())
	}()
	wg.Wait()
	assert.NoError(t, s.SendQueue())

	var got []string
	for _, b := range f.snapshot() {
		got = append(got, b...)
	}
	want := []string{}
	for i := 0; i < 32; i++ {
		want = append(want, fmt.Sprintf("q%d", i))
	}
	sort.Strings(got)
	sort.Strings(want)
	assert.Equal(t, want, got)
	assert.Empty(t, s.EmailQueue)

	f.mu.Lock()
	f.err = fmt.Errorf("boom")
	f.mu.Unlock()
	assert.NoError(t, s.QueueEmail(Email{Subject: "keep", To: []string{"a@b.com"}, TextBody: "x"}))
	assert.Error(t, s.SendQueue())
	assert.Len(t, s.EmailQueue, 1)
}
