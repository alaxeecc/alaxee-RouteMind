package main

import (
	"fmt"
	"strings"
	"time"
)

// Image sites have separate page, thumbnail and file hosts. Never transfer a
// verdict across hosts, or infer a slow download from a slow TLS handshake.
type imageTrial struct {
	node                string
	last, originalUntil time.Time
	losses, samples     int
}

// Only compare two handshakes that were actually attempted. The original
// path starts later, so beating the first leg even with this handicap is
// conservative evidence. Space votes to avoid counting one burst many times.
func (r *Racer) noteImage(host, node string, tier, original time.Duration) {
	if host == "" || node == "" || tier == 0 || original <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.images == nil {
		r.images = make(map[string]imageTrial)
	}
	x := r.images[host]
	if x.node != node || now.Before(x.last) || (!now.Before(x.originalUntil) && now.Sub(x.last) > 15*time.Minute) {
		x = imageTrial{node: node}
	}
	if now.Before(x.originalUntil) || now.Sub(x.last) < 5*time.Second {
		return
	}
	if len(r.images) >= 1024 && x.last.IsZero() {
		for k, old := range r.images {
			if now.Sub(old.last) > 30*time.Minute || now.Before(old.last) {
				delete(r.images, k)
			}
		}
		if len(r.images) >= 1024 {
			return
		}
	}
	x.last = now
	x.samples++
	if tier < 0 || (tier-original >= 150*time.Millisecond && original*5 <= tier*4) {
		x.losses++
	}
	if x.losses >= 3 {
		x.originalUntil = now.Add(30 * time.Minute)
		x.losses, x.samples = 0, 0
	} else if x.samples >= 4 {
		x.losses, x.samples = 0, 0
	}
	r.images[host] = x
}

func (r *Racer) originalFirst(host, node string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	x := r.images[host]
	now := r.now()
	return x.node == node && !now.Before(x.last) && now.Before(x.originalUntil)
}

// Compare sustained, single-connection transfer windows against this same
// host's pre-promotion baseline. This is a reversible trial, not a node ban.
// Ignore low-demand gaps, downloads via IDM, shared suffixes, UDP and route
// changes. Never close a connection or send an extra request.
type webFlow struct {
	id, route string
	start     time.Time
	down      int64
	tier      bool
}

type webTrend struct {
	flow          webFlow
	at, baseline  time.Time
	baselineRoute string
	before, after []float64
}

const transferTrialLimit = 2 * time.Minute

// Existing heavy hosts may never have a pre-promotion baseline. Briefly
// release one persistently slow host for a natural comparison, at most once
// per host per day. Existing tunnels are never restarted to obtain a sample.
type transferTrial struct {
	host  string
	start time.Time
	rate  float64
}

// The site entry can disappear on retreat or eviction. Keep its trial
// timestamp independently, including timestamps written by 24.10.
func (h *Heavy) rememberTrial(key string, at time.Time) {
	if at.IsZero() {
		return
	}
	if h.avoid[key] == nil {
		h.avoid[key] = new(avoidRec)
	}
	if at.After(h.avoid[key].LastTrial) {
		h.avoid[key].LastTrial = at
		h.guardDirty = true
	}
}

func (h *Heavy) trialDue(key string, now time.Time) bool {
	a := h.avoid[key]
	return a == nil || now.Sub(a.LastTrial) >= 24*time.Hour
}

func (h *Heavy) retreat(key string, now time.Time) {
	if site := h.sites[key]; site != nil {
		h.rememberTrial(key, site.LastTrial)
	}
	delete(h.sites, key)
	delete(h.samples, key)
	delete(h.web, key)
	if h.avoid[key] == nil {
		h.avoid[key] = new(avoidRec)
	}
	h.avoid[key].Until = now.Add(30 * time.Minute)
	h.guardDirty, h.dirty = true, true
	h.markChanged(ClassHeavy)
	h.webReturns++
}

// Called with h.mu held. Refresh outside the lock: the core reads List back.
func (h *Heavy) endTrial() {
	delete(h.web, h.trial.host)
	h.trial = transferTrial{}
	h.markChanged(ClassHeavy)
}

func (h *Heavy) slowTransfers(now time.Time, conns []ConnInfo) bool {
	if h.web == nil {
		h.web = make(map[string]webTrend)
	}
	for key, x := range h.web {
		if now.Before(x.at) || now.Sub(x.at) > 15*time.Minute {
			delete(h.web, key)
		}
	}
	current := make(map[string]webFlow)
	for _, c := range conns {
		if c.ID == "" || c.Metadata.Network != "tcp" || skipConn(c) || c.Download < 0 {
			continue
		}
		host := connHost(c)
		if host == "" || heavyKey(host) != host || h.avoided(host, now) {
			continue
		}
		// Count all relevant TCP flows before interpreting their route. A
		// custom route makes the window ambiguous in either input order.
		tier := hasChain(c, "大流量优选")
		ordinary := hasChain(c, GroupRace) || hasChain(c, "均衡优选") || hasChain(c, "SMART-NEXUS")
		if _, exists := current[host]; exists || (!tier && !ordinary) {
			current[host] = webFlow{}
			continue
		}
		current[host] = webFlow{c.ID, strings.Join(c.Chains, "\x00"), c.Start(), c.Download, tier}
	}
	changed := false
	if t := h.trial; t.host != "" && (now.Before(t.start) || now.Sub(t.start) >= transferTrialLimit || h.sites[t.host] == nil) {
		h.endTrial()
		changed = true
	}
	for key, x := range h.web {
		if flow, present := current[key]; flow.id == "" {
			if present || key == h.trial.host {
				x.before = nil
			}
			x.flow, x.after = webFlow{}, nil
			h.web[key] = x
		}
	}
	for key, flow := range current {
		if flow.id == "" || flow.start.IsZero() || flow.start.After(now) {
			if x, ok := h.web[key]; ok {
				x.flow, x.after = webFlow{}, nil
				h.web[key] = x
			}
			continue
		}
		x, exists := h.web[key]
		if !exists && len(h.web) >= 1024 {
			continue
		}
		prev, dt := x.flow, now.Sub(x.at)
		x.flow, x.at = flow, now
		// A different ordinary route invalidates the old comparison immediately,
		// even if no sample on the new one is fast enough to be counted.
		if (!flow.tier && x.baselineRoute != flow.route) || (!x.baseline.IsZero() &&
			(now.Sub(x.baseline) > 15*time.Minute || now.Before(x.baseline))) {
			x.before, x.after, x.baseline = nil, nil, time.Time{}
		}
		if !flow.tier {
			x.baselineRoute = flow.route
		}
		if dt < time.Second || dt > 5*time.Second || prev.id != flow.id || prev.route != flow.route || !prev.start.Equal(flow.start) || flow.down <= prev.down {
			x.after = nil
			if key == h.trial.host {
				x.before = nil
			}
			h.web[key] = x
			continue
		}
		rate := float64(flow.down-prev.down) / dt.Seconds()
		site := h.sites[key]
		if h.trial.host == key {
			if !flow.tier && flow.start.After(h.trial.start) && !h.pending[RuleSetHeavy] && h.providerStateKnown && !h.providerDisabled[RuleSetHeavy] {
				if rate >= 64<<10 {
					x.before = append(x.before, rate)
				} else {
					x.before = nil
				}
				if len(x.before) >= 4 {
					if percentile(x.before, .5)*.4 > h.trial.rate {
						h.retreat(key, now)
					}
					h.endTrial()
					changed = true
					continue
				}
			}
		} else if !flow.tier && (site == nil || site.class() == ClassMedium) {
			if rate >= 256<<10 {
				x.before = append(x.before, rate)
				if len(x.before) > 8 {
					x.before = x.before[1:]
				}
				x.baseline = now
			}
		} else if flow.tier && site != nil && site.class() == ClassHeavy {
			if rate < 64<<10 {
				x.after = nil
			} else {
				x.after = append(x.after, rate)
			}
			if len(x.after) >= 5 {
				tierRate := percentile(x.after, .8)
				if len(x.before) >= 4 && tierRate < .4*percentile(x.before, .5) {
					h.retreat(key, now)
					changed = true
					continue
				}
				if len(x.before) < 4 && tierRate < 512<<10 && h.trial.host == "" &&
					now.Sub(site.LastTrial) >= 24*time.Hour && h.trialDue(key, now) && !h.pending[RuleSetHeavy] &&
					h.providerStateKnown && !h.providerDisabled[RuleSetHeavy] {
					h.trial = transferTrial{key, now, tierRate}
					site.LastTrial = now
					h.rememberTrial(key, now)
					x.baseline = time.Time{}
					h.markChanged(ClassHeavy)
					h.dirty, changed = true, true
					x.before = nil
				}
				x.after = x.after[1:]
			}
		}
		h.web[key] = x
	}
	return changed
}

func (r *Racer) imageReport() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	now, n := r.now(), 0
	for _, x := range r.images {
		if !now.Before(x.last) && now.Before(x.originalUntil) {
			n++
		}
	}
	return fmt.Sprintf("图片握手保护：当前 %d 个主机优先原路径。\r\n", n)
}
