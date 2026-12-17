package web

import (
	"context"
	"errors"
	"log"
	"m365-copilot2api/internal/outbound"
	"time"
)

type proxy_policy struct {
	Mode string `json:"mode"`
	AutoBalance bool `json:"autoBalance"`
	Enabled   bool `json:"enabled"`
	Replace   bool `json:"replace"`
	Recover   bool `json:"recover"`
	Capacity  int  `json:"capacity"`
	Interval  int  `json:"interval"`
	Threshold int  `json:"threshold"`
}

var err_proxy_policy = errors.New("代理容量、检测间隔或失败次数不合法")

func (p proxy_policy) valid() bool {
	return (p.Mode == "" || p.Mode == "exclusive" || p.Mode == "shared" || p.Mode == "round_robin") && p.Capacity > 0 && p.Interval >= 10 && p.Interval <= 86400 && p.Threshold > 0
}

func (v runtimeSettings) proxy_rules() proxy_policy {
	if v.ProxyPolicy != nil {
		p := *v.ProxyPolicy
		if p.Mode == "" {
			p.Mode = "shared"
			if p.Capacity == 1 {
				p.Mode = "exclusive"
			}
		}
		return p
	}
	return proxy_policy{Mode: "round_robin", AutoBalance: true, Enabled: true, Replace: true, Recover: true, Capacity: 1, Interval: 60, Threshold: 3}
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
	if err := s.schedule_proxies(false); err != nil {
		log.Print("代理分配保存失败")
	}
}

func (s *Server) schedule_proxies(force bool) error {
	if !s.proxy_required() || s.tokens == nil {
		return nil
	}
	policy := s.settings.get().proxy_rules()
	accounts := s.tokens.List()
	limit := policy.Capacity
	switch policy.Mode {
	case "round_robin":
		limit = len(accounts)
	case "exclusive":
		limit = 1
	}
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
	movable := map[string][]string{}
	queue := []string{}
	updates := map[string]string{}
	for _, a := range accounts {
		if a.BoundProxy != "" && !a.AutoProxy {
			loads[a.BoundProxy]++
		}
	}
	for _, a := range accounts {
		raw := a.BoundProxy
		if raw != "" {
			if !a.AutoProxy {
				continue
			}
			if !a.ScheduleDisabled && retained[raw] && loads[raw] < limit {
				loads[raw]++
				movable[raw] = append(movable[raw], a.ID)
				continue
			}
			updates[a.ID] = ""
		}
		if !a.ScheduleDisabled {
			queue = append(queue, a.ID)
		}
	}
	cursor := s.proxy_cursor
	pick := func() int {
		best := -1
		for offset := range usable {
			i := (cursor + offset) % len(usable)
			load := loads[usable[i]]
			if load < limit && (best < 0 || load < loads[usable[best]]) {
				best = i
			}
		}
		return best
	}
	bind := func(id string, i int) {
		raw := usable[i]
		updates[id] = raw
		loads[raw]++
		cursor = (i + 1) % len(usable)
	}
	for _, id := range queue {
		i := pick()
		if i < 0 {
			break
		}
		bind(id, i)
	}
	for force || policy.AutoBalance {
		i := pick()
		if i < 0 {
			break
		}
		source := ""
		for _, raw := range usable {
			if len(movable[raw]) > 0 && loads[raw] > loads[usable[i]]+1 && loads[raw] > loads[source] {
				source = raw
			}
		}
		if source == "" {
			break
		}
		last := len(movable[source])-1
		bind(movable[source][last], i)
		movable[source] = movable[source][:last]
		loads[source]--
	}
	if len(updates) > 0 {
		if err := s.tokens.AssignProxies(updates); err != nil {
			return err
		}
		s.proxy_cursor = cursor
	}
	return nil
}
