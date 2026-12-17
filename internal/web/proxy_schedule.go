package web

import (
	"context"
	"errors"
	"log"
	"m365-copilot2api/internal/outbound"
	"time"
)

type proxy_policy struct {
	Enabled   bool `json:"enabled"`
	Replace   bool `json:"replace"`
	Recover   bool `json:"recover"`
	Capacity  int  `json:"capacity"`
	Interval  int  `json:"interval"`
	Threshold int  `json:"threshold"`
}

var err_proxy_policy = errors.New("代理容量、检测间隔或失败次数不合法")

func (p proxy_policy) valid() bool {
	return p.Capacity > 0 && p.Interval >= 10 && p.Interval <= 86400 && p.Threshold > 0
}

func (v runtimeSettings) proxy_rules() proxy_policy {
	if v.ProxyPolicy != nil {
		return *v.ProxyPolicy
	}
	return proxy_policy{Enabled: true, Replace: true, Recover: true, Capacity: 1, Interval: 60, Threshold: 3}
}

func (s *Server) proxy_required() bool {
	if s.settings == nil {
		return false
	}
	v := s.settings.get()
	if v.ProxyPolicy != nil {
		return v.ProxyPolicy.Enabled
	}
	return len(v.ProxyPool) > 0 || outbound.CurrentPool() != nil && len(outbound.ProxyPoolStatus()) > 0
}

func (s *Server) proxy_waiting(id string) bool {
	if s.tokens == nil || !s.proxy_required() {
		return false
	}
	a, ok := s.tokens.Get(id)
	return ok && a.BoundProxy == ""
}

func proxy_wait_error() error {
	return &UpstreamHTTPError{Status: 503, ErrorCode: "proxy_unavailable", Body: "等待可用代理"}
}

func (s *Server) wake_proxy_loop() {
	select {
	case s.proxy_wake <- struct{}{}:
	default:
	}
}

func (s *Server) start_proxy_loop(ctx context.Context) {
	s.proxy_mu.Lock()
	if s.proxy_wake != nil {
		s.proxy_mu.Unlock()
		return
	}
	s.proxy_wake = make(chan struct{}, 1)
	events := s.tokens.ProxyEvents()
	s.proxy_mu.Unlock()
	go func() {
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-events:
				s.proxy_mu.Lock()
				s.assign_proxies()
				s.proxy_mu.Unlock()
				continue
			case <-s.proxy_wake:
			case <-timer.C:
			}
			p := s.settings.get().proxy_rules()
			if p.Enabled {
				s.probe_proxies(ctx, false)
			}
			timer.Reset(time.Duration(p.Interval) * time.Second)
		}
	}()
}

func (s *Server) probe_proxies(ctx context.Context, manual bool) {
	s.probe_mu.Lock()
	defer s.probe_mu.Unlock()
	policy := s.settings.get().proxy_rules()
	if pool := outbound.CurrentPool(); pool != nil {
		pool.CheckScheduled(ctx, manual || policy.Recover, policy.Threshold)
	}
	if ctx.Err() != nil {
		return
	}
	s.proxy_mu.Lock()
	defer s.proxy_mu.Unlock()
	s.assign_proxies()
}

func (s *Server) assign_proxies() {
	if !s.proxy_required() || s.tokens == nil {
		return
	}
	policy := s.settings.get().proxy_rules()
	usable := []string{}
	retained := map[string]bool{}
	for _, row := range outbound.ProxyPoolStatus() {
		raw, _ := row["url"].(string)
		failures, _ := row["failures"].(int)
		retained[raw] = !policy.Replace || failures < policy.Threshold
		if row["healthy"] == true && raw != "" {
			usable = append(usable, raw)
		}
	}
	loads := map[string]int{}
	queue := []string{}
	updates := map[string]string{}
	for _, a := range s.tokens.List() {
		if a.BoundProxy != "" && (!a.AutoProxy || retained[a.BoundProxy] && !a.ScheduleDisabled) {
			loads[a.BoundProxy]++
			continue
		}
		if a.BoundProxy != "" {
			updates[a.ID] = ""
		}
		if !a.ScheduleDisabled {
			queue = append(queue, a.ID)
		}
	}
	for _, id := range queue {
		best := ""
		for _, raw := range usable {
			if loads[raw] < policy.Capacity && (best == "" || loads[raw] < loads[best]) {
				best = raw
			}
		}
		if best == "" {
			break
		}
		updates[id] = best
		loads[best]++
	}
	if len(updates) > 0 {
		if err := s.tokens.AssignProxies(updates); err != nil {
			log.Print("代理分配保存失败")
		}
	}
}
