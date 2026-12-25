package feishubridge

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAlertCoalescerWindowAndSize(t *testing.T) {
	received := make(chan string, 4)
	c := NewAlertCoalescer(50*time.Millisecond, 2, func(id string, items []CoalescedAlertItem) {
		received <- fmt.Sprintf("%s:%d:%s", id, len(items), items[0].TaskIDs[0])
	})
	defer c.Close()
	first := CoalescedAlertItem{TaskIDs: []string{"one"}}
	c.Add("a", first)
	first.TaskIDs[0] = "two"
	c.Add("a", first)
	select {
	case got := <-received:
		if got != "a:2:one" {
			t.Fatal(got)
		}
	default:
		t.Fatal("full batch was not delivered immediately")
	}
	c.Add("b", first)
	select {
	case got := <-received:
		if got != "b:1:two" {
			t.Fatal(got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timer failed")
	}
}

func TestAlertCoalescerFlushAndClose(t *testing.T) {
	var got []string
	c := NewAlertCoalescer(0, 0, func(id string, items []CoalescedAlertItem) { got = append(got, fmt.Sprintf("%s:%d", id, len(items))) })
	if c.window != 25*time.Second || c.maxBatch != 10 {
		t.Fatal("defaults")
	}
	for i := 0; i < 10; i++ {
		c.Add("a", CoalescedAlertItem{})
	}
	c.Add("a", CoalescedAlertItem{})
	c.Add("b", CoalescedAlertItem{})
	c.Flush("a")
	c.Flush("a")
	c.Close()
	c.Close()
	if c.Add("b", CoalescedAlertItem{}) || !reflect.DeepEqual(got, []string{"a:10", "a:1", "b:1"}) {
		t.Fatal(got)
	}
}

func TestAlertCoalescerCloseDuringDelivery(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	c := NewAlertCoalescer(time.Hour, 1, func(string, []CoalescedAlertItem) { close(started); <-release })
	go c.Add("x", CoalescedAlertItem{})
	<-started
	done := make(chan struct{})
	go func() { c.Close(); close(done) }()
	select {
	case <-done:
		t.Fatal("close did not wait for delivery")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("close blocked")
	}
}

func TestAlertCoalescerConcurrent(t *testing.T) {
	var mu sync.Mutex
	got := map[string]int{}
	c := NewAlertCoalescer(time.Microsecond, 4, func(chat string, items []CoalescedAlertItem) {
		mu.Lock()
		defer mu.Unlock()
		if len(items) > 4 {
			t.Error("oversized batch")
		}
		for _, item := range items {
			got[chat+item.Title]++
		}
	})
	var wg sync.WaitGroup
	accepted := make(chan string, 800)
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			chat := fmt.Sprint(n % 3)
			for i := 0; i < 100; i++ {
				title := fmt.Sprintf("-%d-%d", n, i)
				if c.Add(chat, CoalescedAlertItem{Title: title}) {
					accepted <- chat + title
				}
				if i%7 == 0 {
					c.Flush(chat)
				}
				if n == 0 && i == 80 {
					c.Close()
				}
			}
		}()
	}
	wg.Wait()
	c.Close()
	close(accepted)
	for key := range accepted {
		if got[key] != 1 {
			t.Fatalf("%s delivered %d times", key, got[key])
		}
		delete(got, key)
	}
	if len(got) > 0 {
		t.Fatal(got)
	}
}

func TestFormatCoalescedAlertBatch(t *testing.T) {
	at := time.Date(2026, 1, 1, 1, 2, 3, 0, time.UTC)
	items := []CoalescedAlertItem{
		{Title: "任务ID：123", Level: "P0", CreatedAt: at, Summary: "失败\n原始摘要 task_id=456", TaskIDs: []string{"123"}},
		{Title: "task ID: 123", Level: "P1", CreatedAt: at, Summary: "再次失败"},
	}
	out := FormatCoalescedAlertBatch("监控", items)
	instructions, payload, _ := strings.Cut(out, "\n")
	for _, s := range []string{"同根因合查", "异根因分查", "免重查"} {
		if !strings.Contains(instructions, s) {
			t.Fatal(out)
		}
	}
	var env struct {
		ChatName string               `json:"chat_name"`
		Alerts   []CoalescedAlertItem `json:"alerts"`
	}
	if err := json.Unmarshal([]byte(payload), &env); err != nil || env.ChatName != "监控" || len(env.Alerts) != 2 {
		t.Fatal(out, err)
	}
	if len(items[0].TaskIDs) != 1 || items[1].TaskIDs != nil {
		t.Fatal("input mutated")
	}
	items[0].TaskIDs = []string{"123", "456"}
	items[1].TaskIDs = []string{"123"}
	if !reflect.DeepEqual(items, env.Alerts) {
		t.Fatal(out)
	}
}
