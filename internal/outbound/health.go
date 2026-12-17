package outbound

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

func redactProxy(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid>"
	}
	if u.User != nil {
		u.User = url.User(u.User.Username())
	}
	return u.String()
}

func (p *Pool) Check(ctx context.Context, raw string) (time.Duration, error) {
	p.mu.Lock()
	var e *poolEntry
	for _, item := range p.entries {
		if item.raw == raw {
			e = item
			break
		}
	}
	p.mu.Unlock()
	if e == nil {
		return 0, http.ErrNoLocation
	}
	return p.check_entry(ctx, e)
}

func (p *Pool) check_entry(ctx context.Context, e *poolEntry) (time.Duration, error) {
	target := os.Getenv("M365_PROXY_HEALTH_URL")
	if target == "" {
		target = "http://www.msftconnecttest.com/connecttest.txt"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	var lat time.Duration
	status := "unreachable"
	var transport_err error
	if err == nil {
		start := time.Now()
		resp, request_err := e.clients.HTTP.Do(req)
		lat = time.Since(start)
		transport_err = request_err
		err = request_err
		if err != nil {
			log.Printf("proxy health failed proxy=%s target=%s latency=%s err=%v", redactProxy(e.raw), target, lat, err)
		} else {
			resp.Body.Close()
			status = "reachable"
			if resp.StatusCode >= 500 {
				status = "upstream_error"
				err = fmt.Errorf("proxy reachable; upstream returned %s", resp.Status)
			} else if resp.StatusCode >= 400 {
				err = fmt.Errorf("proxy reachable; target returned %s", resp.Status)
			}
		}
	}
	if ctx.Err() == context.Canceled && err != nil {
		return lat, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, current := range p.entries {
		if current != e {
			continue
		}
		if req != nil {
			p.mark_locked(e.raw, transport_err)
		}
		e.health = status
		e.lastCheck = time.Now()
		e.latency = lat
		if err != nil {
			e.probe_failures++
			e.lastError = err.Error()
		} else {
			e.probe_failures = 0
			e.lastError = ""
		}
		break
	}
	return lat, err
}

func (p *Pool) CheckAll(ctx context.Context) []map[string]any {
	p.CheckScheduled(ctx, true, 0)
	return p.List()
}

func (p *Pool) CheckScheduled(ctx context.Context, recover_failed bool, threshold int) {
	if p == nil || ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	entries := make([]*poolEntry, 0, len(p.entries))
	for _, e := range p.entries {
		if !recover_failed && threshold > 0 && e.probe_failures >= threshold {
			continue
		}
		entries = append(entries, e)
	}
	p.mu.Unlock()

	var workers sync.WaitGroup
	slots := make(chan struct{}, 8)
	defer workers.Wait()
	for _, e := range entries {
		select {
		case <-ctx.Done():
			return
		case slots <- struct{}{}:
		}
		workers.Add(1)
		go func(entry *poolEntry) {
			defer workers.Done()
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			p.check_entry(c, entry)
		}(e)
	}
}
